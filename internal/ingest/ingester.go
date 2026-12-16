package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"next-ops/internal/agent"
	"next-ops/internal/report"
	"next-ops/internal/store"
)

type Ingester struct {
	leader    *agent.Leader
	dedup     *Deduplicator
	burst     *BurstDetector   // ← جدید
	queue     *Queue
	maxGroup  int
	store     *store.Store
	burstMode bool             // در حین flush burst فعال
}

type Config struct {
	Leader        *agent.Leader
	DedupTTL      time.Duration
	Workers       int
	QueueSize     int
	MaxPerGroup   int
	Store         *store.Store
	BurstWindow   time.Duration  // ← جدید (default 60s)
	BurstThreshold int           // ← جدید (default 5)
}

func New(cfg Config) *Ingester {
	if cfg.DedupTTL <= 0 {
		cfg.DedupTTL = 5 * time.Minute
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 3
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 100
	}
	if cfg.MaxPerGroup <= 0 {
		cfg.MaxPerGroup = 20
	}
	if cfg.BurstWindow <= 0 {
		cfg.BurstWindow = 60 * time.Second
	}
	if cfg.BurstThreshold <= 0 {
		cfg.BurstThreshold = 5
	}

	i := &Ingester{
		leader:   cfg.Leader,
		dedup:    NewDeduplicator(cfg.DedupTTL),
		queue:    NewQueue(cfg.Workers, cfg.QueueSize),
		maxGroup: cfg.MaxPerGroup,
		store:    cfg.Store,
	}

	i.burst = NewBurstDetector(
		cfg.BurstWindow,
		cfg.BurstThreshold,
		i.flushAlerts,
	)

	return i
}

func (i *Ingester) Close(ctx context.Context) error {
	i.dedup.Close()
	i.burst.Close()
	return i.queue.Close(ctx)
}

// Submit filters + dedups alerts, then feeds them to the burst detector.
func (i *Ingester) Submit(payload Payload) {
	var firing []Alert
	for _, a := range payload.Alerts {
		if a.Status == "resolved" {
			i.dedup.Forget(a.Fingerprint)
			slog.Info("ingest: alert resolved",
				"fingerprint", a.Fingerprint,
				"alertname", a.Alertname)
			continue
		}
		if a.Status != "firing" {
			continue
		}
		if !i.dedup.ShouldProcess(a.Fingerprint) {
			slog.Info("ingest: duplicate skipped", "fingerprint", a.Fingerprint)
			continue
		}
		firing = append(firing, a)
	}

	if len(firing) == 0 {
		return
	}

	slog.Info("ingest: accepted alerts",
		"count", len(firing),
		"group_key", payload.GroupKey)

	// Feed each alert to the burst detector. Alert must carry GroupKey
	// so we can render it later.
	for _, a := range firing {
		if a.GroupKey == "" {
			a.GroupKey = payload.GroupKey
		}
		i.burst.Add(a)
	}
}

// flushAlerts is called by the BurstDetector when a window closes or a
// burst threshold is reached.
func (i *Ingester) flushAlerts(alerts []Alert, isBurst bool) {
	if isBurst {
		// All alerts → ONE investigation.
		g := Group{
			Key:    fmt.Sprintf("burst-%d", time.Now().Unix()),
			Alerts: alerts,
			Mode:   "burst",
		}
		ok := i.queue.Enqueue(func(ctx context.Context) {
			i.investigate(ctx, g)
		})
		if !ok {
			slog.Warn("ingest: burst dropped (queue full)",
				"alerts", len(alerts))
		}
		return
	}

	// Normal mode → group by namespace/alertname as before.
	groups := GroupBy(alerts, "", i.maxGroup)
	slog.Info("ingest: normal grouping",
		"alerts", len(alerts),
		"groups", len(groups))

	for _, g := range groups {
		g := g
		g.Mode = "normal"
		ok := i.queue.Enqueue(func(ctx context.Context) {
			i.investigate(ctx, g)
		})
		if !ok {
			slog.Warn("ingest: group dropped (queue full)",
				"group_key", g.Key)
		}
	}
}

func (i *Ingester) investigate(ctx context.Context, g Group) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	startedAt := time.Now()
	slog.Info("ingest: investigation starting",
		"group_key", g.Key,
		"mode", g.Mode,
		"alerts", len(g.Alerts))

	prompt := buildAlertPrompt(g)

	reportText, err := i.leader.Run(ctx, prompt)
	completedAt := time.Now()
	durationMs := int(completedAt.Sub(startedAt).Milliseconds())

	if err != nil {
		slog.Error("ingest: investigation failed",
			"group_key", g.Key,
			"mode", g.Mode,
			"err", err)
		return
	}

	slog.Info("ingest: investigation completed",
		"group_key", g.Key,
		"mode", g.Mode,
		"alerts", len(g.Alerts),
		"duration_ms", durationMs,
		"report_bytes", len(reportText))

	fmt.Fprintln(os.Stdout, "\n===== INVESTIGATION =====")
	fmt.Fprintf(os.Stdout, "mode: %s\n", g.Mode)
	fmt.Fprintf(os.Stdout, "alerts: %d\n", len(g.Alerts))
	fmt.Fprintln(os.Stdout, "-----")
	fmt.Fprintln(os.Stdout, reportText)
	fmt.Fprintln(os.Stdout, "========================")

	if i.store != nil {
		i.persist(ctx, g, reportText, startedAt, completedAt, durationMs)
	}
}

func (i *Ingester) persist(ctx context.Context, g Group, raw string, startedAt, completedAt time.Time, durationMs int) {
	parsed := report.Parse(raw)

	status := "succeeded"
	if strings.Contains(strings.ToLower(parsed.Summary), "no clear signal") {
		status = "no_signal"
	}

	inv := &store.Investigation{
		Source:            "alertmanager",
		GroupKey:          ptr(g.Key),
		AlertCount:        len(g.Alerts),
		AlertFingerprints: alertFingerprints(g.Alerts),
		Alertnames:        alertnames(g.Alerts),
		Domain:            ptr(firstLabel(g.Alerts, "domain")),
		Env:               ptr(firstLabel(g.Alerts, "env")),
		Namespaces:        uniqueLabels(g.Alerts, "namespace"),
		Services:          uniqueLabels(g.Alerts, "service"),
		Severities:        uniqueLabels(g.Alerts, "severity"),
		Language:          ptr("en"),
		Status:            status,
		Confidence:        ptr(parsed.Confidence),
		Summary:           ptr(parsed.Summary),
		Findings:          parsed.Findings,
		RootCause:         ptr(parsed.RootCause),
		OpenQuestions:     parsed.OpenQuestions,
		RawReport:         raw,
		StartedAt:         startedAt,
		CompletedAt:       &completedAt,
		DurationMs:        durationMs,
		Mode:              &g.Mode,   // ← جدید
	}

	persistCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	id, err := i.store.Save(persistCtx, inv)
	if err != nil {
		slog.Error("ingest: persist failed", "err", err)
		return
	}
	slog.Info("ingest: investigation persisted", "id", id, "mode", g.Mode)
}

// buildAlertPrompt builds a different prompt for burst vs normal.
func buildAlertPrompt(g Group) string {
	if g.Mode == "burst" {
		return buildBurstPrompt(g)
	}
	return buildNormalPrompt(g)
}

func buildBurstPrompt(g Group) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%d alerts fired within a short time window. These alerts span multiple services and namespaces. Investigate and produce ONE unified RCA report.\n\n", len(g.Alerts))

	b.WriteString("## BURST — shared root cause likely\n\n")
	b.WriteString("Alert storms like this are almost always caused by ONE underlying issue:\n")
	b.WriteString("- network partition or DNS failure\n")
	b.WriteString("- node / cluster failure\n")
	b.WriteString("- shared dependency outage (DB, cache, message bus)\n")
	b.WriteString("- bad deploy affecting multiple services\n")
	b.WriteString("- resource exhaustion (disk, memory, CPU) on shared infrastructure\n\n")

	b.WriteString("## Your mission\n\n")
	b.WriteString("1. DO NOT investigate each alert individually.\n")
	b.WriteString("2. Look at the BIG PICTURE: which services, namespaces, clusters are affected?\n")
	b.WriteString("3. Start with infrastructure-level checks (nodes, network, cluster state).\n")
	b.WriteString("4. Look for SHARED signals: same node? same error message? same time onset?\n")
	b.WriteString("5. Produce ONE report with ONE root cause hypothesis.\n\n")

	b.WriteString("## Alerts\n\n")
	// گروه‌بندی برای خوانایی
	byService := map[string][]Alert{}
	for _, a := range g.Alerts {
		svc := a.Labels["service"]
		if svc == "" {
			svc = a.Alertname
		}
		byService[svc] = append(byService[svc], a)
	}

	b.WriteString("### Alerts by service\n\n")
	for svc, alerts := range byService {
		fmt.Fprintf(&b, "**%s** (%d alerts):\n", svc, len(alerts))
		for _, a := range alerts {
			ns := a.Labels["namespace"]
			fmt.Fprintf(&b, "- [%s] %s (ns=%s, at=%s)\n",
				a.Alertname, a.Severity, ns, a.StartsAt.Format(time.RFC3339))
		}
		b.WriteString("\n")
	}

	b.WriteString("## First occurrence\n\n")
	var earliest time.Time
	for _, a := range g.Alerts {
		if earliest.IsZero() || a.StartsAt.Before(earliest) {
			earliest = a.StartsAt
		}
	}
	fmt.Fprintf(&b, "Earliest alert: %s\n", earliest.Format(time.RFC3339))
	b.WriteString("Investigate what happened RIGHT BEFORE this time.\n\n")

	b.WriteString("## Delegation\n\n")
	b.WriteString("Delegate to the investigator that covers this domain/env.\n")
	b.WriteString("Ask the investigator to focus on infrastructure-level causes FIRST, then service-level.\n")
	b.WriteString("Return the investigator's report VERBATIM as your final answer.\n")

	return b.String()
}

func buildNormalPrompt(g Group) string {
	var b strings.Builder

	if len(g.Alerts) == 1 {
		b.WriteString("An alert has fired. Investigate and produce an RCA report.\n\n")
	} else {
		fmt.Fprintf(&b, "%d related alerts fired together. Investigate and produce a single RCA report.\n\n", len(g.Alerts))
	}

	b.WriteString("## Alerts\n\n")
	for i, a := range g.Alerts {
		fmt.Fprintf(&b, "### Alert %d/%d\n", i+1, len(g.Alerts))
		fmt.Fprintf(&b, "- alertname: %s\n", a.Alertname)
		if a.Severity != "" {
			fmt.Fprintf(&b, "- severity: %s\n", a.Severity)
		}
		for _, k := range []string{"domain", "env", "service", "namespace", "cluster", "pod", "instance"} {
			if v := a.Labels[k]; v != "" {
				fmt.Fprintf(&b, "- %s: %s\n", k, v)
			}
		}
		for _, k := range []string{"summary", "description", "first_step"} {
			if v := a.Annotations[k]; v != "" {
				fmt.Fprintf(&b, "- %s: %s\n", k, v)
			}
		}
		fmt.Fprintf(&b, "- starts_at: %s\n\n", a.StartsAt.Format(time.RFC3339))
	}

	b.WriteString("## Delegation\n\n")
	b.WriteString("Delegate to the investigator that matches the domain/env labels.\n")
	b.WriteString("Return the investigator's report VERBATIM as your final answer.\n")

	return b.String()
}

// ── helpers ────────────────────────────────────────────────────────────

func ptr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func alertFingerprints(alerts []Alert) []string {
	out := make([]string, 0, len(alerts))
	for _, a := range alerts {
		if a.Fingerprint != "" {
			out = append(out, a.Fingerprint)
		}
	}
	return out
}

func alertnames(alerts []Alert) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range alerts {
		if a.Alertname != "" && !seen[a.Alertname] {
			seen[a.Alertname] = true
			out = append(out, a.Alertname)
		}
	}
	return out
}

func firstLabel(alerts []Alert, key string) string {
	for _, a := range alerts {
		if v := a.Labels[key]; v != "" {
			return v
		}
	}
	return ""
}

func uniqueLabels(alerts []Alert, key string) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range alerts {
		if v := a.Labels[key]; v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}