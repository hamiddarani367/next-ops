package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"next-ops/config"
	"next-ops/internal/agent"
	"next-ops/internal/chat"
	"next-ops/internal/ingest"
	"next-ops/internal/store"
)

func newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start the NextOps HTTP server",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe()
		},
	}
}

func runServe() error {
	cfg, err := config.Load(config.LoadOptions{})
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Chat session store (Redis).
	chatStore, err := chat.NewStore(ctx)
	if err != nil {
		return fmt.Errorf("chat store: %w", err)
	}
	defer chatStore.Close()

	// Postgres store (optional — if DSN is empty, persistence is disabled).
	var invStore *store.Store
	dsn := buildDSN(cfg.Database.Postgres)
	if dsn != "" {
		invStore, err = store.New(ctx, dsn)
		if err != nil {
			return fmt.Errorf("postgres store: %w", err)
		}
		defer invStore.Close()
	} else {
		slog.Warn("postgres DSN empty — investigations will not be persisted")
	}

	// Build each worker once at startup.
	workers := make(map[string]*agent.Worker, len(cfg.Workers))
	for _, wc := range cfg.Workers {
		w, err := agent.NewWorker(ctx, wc, cfg.LLM)
		if err != nil {
			for _, opened := range workers {
				_ = opened.Close()
			}
			return fmt.Errorf("build worker %q: %w", wc.Name, err)
		}
		workers[wc.Name] = w
	}

	// Leader (only when > 1 worker).
	var leader *agent.Leader
	if len(workers) > 1 {
		leader, err = agent.NewLeader(cfg.Leader, workers, cfg.LLM)
		if err != nil {
			for _, w := range workers {
				_ = w.Close()
			}
			return fmt.Errorf("build leader: %w", err)
		}
	}

	// Alert ingester (dedup + grouping + bounded worker pool).
	var ing *ingest.Ingester
	if leader != nil {
		ing = ingest.New(ingest.Config{
			Leader:         leader,
			DedupTTL:       5 * time.Minute,
			Workers:        3,
			QueueSize:      100,
			MaxPerGroup:    20,
			Store:          invStore,
			BurstWindow:    60 * time.Second, // ← جدید
			BurstThreshold: 5,
		})
	}

	s := &server{
		cfg:      cfg,
		workers:  workers,
		leader:   leader,
		ingester: ing,
		store:    invStore,
		sessions: chatStore,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", handleHealth)
	mux.HandleFunc("/webhook/alertmanager", s.handleAlertmanager)
	mux.HandleFunc("/api/v1/chat/stream", s.handleChatStream)
	mux.HandleFunc("/api/v1/workers", s.handleWorkers)
	mux.HandleFunc("/api/v1/investigations", s.handleInvestigationsList)
	mux.HandleFunc("/api/v1/investigations/stats", s.handleInvestigationStats)
	mux.HandleFunc("/api/v1/investigations/", s.handleInvestigationGet)

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.App.Port),
		Handler:           corsMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("http server listening",
			"addr", srv.Addr,
			"app", cfg.App.Name,
			"workers", len(workers),
			"leader", leader != nil,
			"ingester", ing != nil,
			"store", invStore != nil)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	if ing != nil {
		if err := ing.Close(shutdownCtx); err != nil {
			slog.Warn("ingester shutdown: timeout", "err", err)
		} else {
			slog.Info("ingester drained")
		}
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-shutdownCtx.Done():
		slog.Warn("shutdown timeout — some requests may be incomplete")
	}

	for _, w := range workers {
		_ = w.Close()
	}

	slog.Info("server stopped")
	return nil
}

// ---- CORS -----------------------------------------------------------------

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = "*"
		}

		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Accept")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "86400")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// ---- server ---------------------------------------------------------------

type server struct {
	cfg      *config.Config
	workers  map[string]*agent.Worker
	leader   *agent.Leader
	ingester *ingest.Ingester
	store    *store.Store
	sessions *chat.Store
	wg       sync.WaitGroup
}

type chatRunner interface {
	Chat(ctx context.Context, history []agent.Message, on agent.EventHandler) error
}

func (s *server) resolveRunner(workerName string) (chatRunner, error) {
	if workerName != "" {
		w, ok := s.workers[workerName]
		if !ok {
			return nil, fmt.Errorf("worker %q not found", workerName)
		}
		return w, nil
	}

	if len(s.workers) == 1 {
		for _, w := range s.workers {
			return w, nil
		}
	}

	if s.leader == nil {
		return nil, fmt.Errorf("no leader configured")
	}
	return s.leader, nil
}

// ---- chat SSE -------------------------------------------------------------

type chatRequest struct {
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
	Worker    string `json:"worker,omitempty"`
}

func (s *server) handleChatStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		http.Error(w, "message required", http.StatusBadRequest)
		return
	}

	runner, err := s.resolveRunner(req.Worker)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	sessionID, history, err := s.sessions.GetOrCreate(r.Context(), req.SessionID)
	if err != nil {
		slog.Error("chat: get session", "err", err)
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}

	userMsg := agent.Message{Role: "user", Content: req.Message}
	history = append(history, userMsg)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	send := func(event string, payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	_ = send("status", map[string]string{
		"session_id": sessionID,
		"message":    "در حال اتصال به دستیار...",
	})

	var assistantText strings.Builder

	err = runner.Chat(r.Context(), history, func(ev agent.Event) error {
		switch ev.Type {
		case agent.EventText:
			assistantText.WriteString(ev.Text)
			return send("delta", map[string]string{"text": ev.Text})
		case agent.EventToolStart:
			return send("tool", map[string]string{
				"name":   ev.ToolName,
				"status": "running",
			})
		case agent.EventToolEnd:
			return send("tool", map[string]string{
				"name":   ev.ToolName,
				"status": ev.Status,
			})
		case agent.EventDone:
			return nil
		}
		return nil
	})

	if err != nil {
		_ = send("error", map[string]string{"error": err.Error()})
		return
	}

	persistCtx, cancelPersist := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPersist()

	if err := s.sessions.Append(persistCtx, sessionID, userMsg); err != nil {
		slog.Warn("chat: append user message", "session", sessionID, "err", err)
	}
	if txt := assistantText.String(); txt != "" {
		if err := s.sessions.Append(persistCtx, sessionID,
			agent.Message{Role: "assistant", Content: txt}); err != nil {
			slog.Warn("chat: append assistant message", "session", sessionID, "err", err)
		}
	}

	_ = send("done", map[string]string{"session_id": sessionID})
}

func (s *server) handleWorkers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	type workerInfo struct {
		Name         string   `json:"name"`
		Description  string   `json:"description"`
		Capabilities []string `json:"capabilities"`
	}

	out := make([]workerInfo, 0, len(s.cfg.Workers))
	for _, wc := range s.cfg.Workers {
		out = append(out, workerInfo{
			Name:         wc.Name,
			Description:  wc.Description,
			Capabilities: wc.Capabilities,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// ---- Alertmanager webhook -------------------------------------------------

type AlertmanagerPayload struct {
	Version           string            `json:"version"`
	GroupKey          string            `json:"groupKey"`
	Status            string            `json:"status"`
	Receiver          string            `json:"receiver"`
	GroupLabels       map[string]string `json:"groupLabels"`
	CommonLabels      map[string]string `json:"commonLabels"`
	CommonAnnotations map[string]string `json:"commonAnnotations"`
	ExternalURL       string            `json:"externalURL"`
	Alerts            []Alert           `json:"alerts"`
}

type Alert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
}

func (s *server) handleAlertmanager(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		slog.Warn("alertmanager: read body failed", "err", err)
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}

	preview := string(bodyBytes)
	if len(preview) > 500 {
		preview = preview[:500] + "...(truncated)"
	}
	slog.Info("alertmanager: webhook body",
		"bytes", len(bodyBytes),
		"preview", preview)

	var payload AlertmanagerPayload
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		slog.Warn("alertmanager: bad payload",
			"err", err,
			"body", preview)
		http.Error(w, "bad payload: "+err.Error(), http.StatusBadRequest)
		return
	}

	slog.Info("alertmanager: webhook received",
		"status", payload.Status,
		"alerts", len(payload.Alerts),
		"group_key", payload.GroupKey,
		"receiver", payload.Receiver)

	if s.ingester == nil {
		slog.Warn("alertmanager: ingester not configured, dropping payload")
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ing := ingest.Payload{
		GroupKey: payload.GroupKey,
		Alerts:   make([]ingest.Alert, 0, len(payload.Alerts)),
	}
	for _, a := range payload.Alerts {
		ing.Alerts = append(ing.Alerts, ingest.Alert{
			Fingerprint: a.Fingerprint,
			Status:      a.Status,
			Alertname:   a.Labels["alertname"],
			Severity:    a.Labels["severity"],
			Labels:      a.Labels,
			Annotations: a.Annotations,
			StartsAt:    a.StartsAt,
			EndsAt:      a.EndsAt,
		})
	}

	s.ingester.Submit(ing)

	w.WriteHeader(http.StatusAccepted)
}

// ---- investigations endpoints ---------------------------------------------

// GET /api/v1/investigations
//
// Query params (all optional):
//
//	domain, env, status, confidence, worker_name, limit, offset
//
// Response: { items: [...], total: N, limit, offset }
func (s *server) handleInvestigationsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "persistence disabled")
		return
	}

	q := r.URL.Query()
	f := store.ListFilter{
		Domain:     q.Get("domain"),
		Env:        q.Get("env"),
		Status:     q.Get("status"),
		Confidence: q.Get("confidence"),
		WorkerName: q.Get("worker_name"),
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil {
		f.Limit = n
	}
	if n, err := strconv.Atoi(q.Get("offset")); err == nil {
		f.Offset = n
	}

	result, err := s.store.ListWithFilter(r.Context(), f)
	if err != nil {
		slog.Error("investigations: list", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "list failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// GET /api/v1/investigations/{id}
func (s *server) handleInvestigationGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "persistence disabled")
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/v1/investigations/")
	if id == "" || strings.Contains(id, "/") {
		writeJSONError(w, http.StatusBadRequest, "invalid id")
		return
	}

	inv, err := s.store.Get(r.Context(), id)
	if err != nil {
		slog.Warn("investigation get", "id", id, "err", err)
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// GET /api/v1/investigations/stats
func (s *server) handleInvestigationStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "persistence disabled")
		return
	}

	st, err := s.store.Stats(r.Context())
	if err != nil {
		slog.Error("investigations: stats", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "stats failed")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// ---- helpers --------------------------------------------------------------

func buildDSN(p config.Postgres) string {
	if p.Host == "" || p.User == "" || p.Database == "" {
		return ""
	}
	ssl := p.SSLMode
	if ssl == "" {
		ssl = "disable"
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=%s",
		p.User, p.Password, p.Host, p.Port, p.Database, ssl)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
