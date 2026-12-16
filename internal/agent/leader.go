package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"next-ops/config"
)

const (
	defaultLeaderMaxIterations = 10
	delegateToolName           = "delegate_task"
)

// Leader is the orchestrator agent. It owns a set of workers and exposes
// exactly one tool to the model: delegate_task.
type Leader struct {
	name     string
	prompt   string
	llm      *LLMClient
	workers  map[string]*Worker
	toolDefs []ToolDefinition
	maxIter  int
}

// NewLeader builds a leader on top of already-created workers. The leader
// does NOT own the workers' MCP connections — the caller closes them.
func NewLeader(cfg config.Leader, workers map[string]*Worker, llmCfg config.LLM) (*Leader, error) {
	if len(workers) == 0 {
		return nil, fmt.Errorf("leader %q: no workers provided", cfg.Name)
	}
	if strings.TrimSpace(cfg.SystemPrompt) == "" {
		return nil, fmt.Errorf("leader %q: SystemPrompt is empty", cfg.Name)
	}

	maxIter := cfg.MaxIterations
	if maxIter <= 0 {
		maxIter = defaultLeaderMaxIterations
	}

	return &Leader{
		name:     cfg.Name,
		prompt:   cfg.SystemPrompt,
		llm:      NewLLMClient(llmCfg),
		workers:  workers,
		toolDefs: []ToolDefinition{delegateToolDef(workers)},
		maxIter:  maxIter,
	}, nil
}

func (l *Leader) Name() string { return l.name }

// Run is a non-streaming variant of Chat.
func (l *Leader) Run(ctx context.Context, task string) (string, error) {
	var out strings.Builder
	err := l.Chat(ctx, []Message{{Role: "user", Content: task}}, func(ev Event) error {
		if ev.Type == EventText {
			out.WriteString(ev.Text)
		}
		return nil
	})
	return strings.TrimSpace(out.String()), err
}

// Chat executes a conversation and emits events.
//
// Special behavior: when delegate_task returns a structured report, the
// leader does NOT call the LLM again. It normalizes the report and emits
// it once, verbatim. This prevents the model from appending a summary,
// translation, or commentary.
func (l *Leader) Chat(ctx context.Context, history []Message, on EventHandler) error {
	if len(history) == 0 || history[0].Role != "system" {
		history = append([]Message{{Role: "system", Content: l.prompt}}, history...)
	}

	for i := 0; i < l.maxIter; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		reply, err := l.llm.Chat(ctx, history, l.toolDefs)
		if err != nil {
			return fmt.Errorf("leader %q iteration %d: %w", l.name, i, err)
		}
		history = append(history, reply)

		// No tool calls → this is a final text answer from the leader itself.
		if len(reply.ToolCalls) == 0 {
			if reply.Content != "" {
				if err := on(Event{Type: EventText, Text: reply.Content}); err != nil {
					return err
				}
			}
			return on(Event{Type: EventDone})
		}

		// Content before tool calls (e.g. "I'll ask the investigator...").
		if reply.Content != "" {
			if err := on(Event{Type: EventText, Text: reply.Content}); err != nil {
				return err
			}
		}

		for _, tc := range reply.ToolCalls {
			if err := on(Event{
				Type:     EventToolStart,
				ToolName: tc.Function.Name,
				Status:   "running",
			}); err != nil {
				return err
			}

			result, callErr := l.handleToolCall(ctx, tc, on)
			status := "ok"
			if callErr != nil {
				status = "error"
				result = errorJSON(callErr)
			}

			if err := on(Event{
				Type:     EventToolEnd,
				ToolName: tc.Function.Name,
				Status:   status,
			}); err != nil {
				return err
			}

			// Structured-report fast path.
			if tc.Function.Name == delegateToolName && callErr == nil {
				var parsed struct {
					WorkerName string `json:"worker_name"`
					Result     string `json:"result"`
				}
				if err := json.Unmarshal([]byte(result), &parsed); err == nil {
					normalized := normalizeReport(parsed.Result)

					fmt.Printf("[DEBUG] isStructuredReport=%v, normalized[:200]=%q\n",
						isStructuredReport(normalized), head(normalized, 200))

					if isStructuredReport(normalized) {
						if err := on(Event{Type: EventText, Text: normalized}); err != nil {
							return err
						}
						return on(Event{Type: EventDone})
					}
				} else {
					fmt.Printf("[DEBUG] json.Unmarshal failed: %v, raw=%q\n", err, head(result, 200))
				}
			}
			history = append(history, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    result,
			})
		}
	}

	return fmt.Errorf("leader %q hit max iterations (%d)", l.name, l.maxIter)
}

func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// handleToolCall dispatches one delegate_task and bubbles up ONLY the
// worker's tool events (start/end) so the UI shows progress. Text content
// is accumulated silently and returned; the caller (Chat) decides whether
// to send it once.
func (l *Leader) handleToolCall(ctx context.Context, tc ToolCall, on EventHandler) (string, error) {
	if tc.Function.Name != delegateToolName {
		return "", fmt.Errorf("unknown tool %q", tc.Function.Name)
	}

	var args struct {
		WorkerName string `json:"worker_name"`
		Task       string `json:"task"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(args.Task) == "" {
		return "", fmt.Errorf("task cannot be empty")
	}

	w, ok := l.workers[args.WorkerName]
	if !ok {
		return "", fmt.Errorf("worker %q not registered", args.WorkerName)
	}

	var out strings.Builder
	err := w.Chat(ctx, []Message{{Role: "user", Content: args.Task}}, func(ev Event) error {
		switch ev.Type {
		case EventText:
			out.WriteString(ev.Text)
			return nil
		case EventToolStart, EventToolEnd:
			return on(ev)
		case EventDone:
			return nil
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	payload, _ := json.Marshal(map[string]string{
		"worker_name": args.WorkerName,
		"result":      strings.TrimSpace(out.String()),
	})
	return string(payload), nil
}

// normalizeReport forces the report into the expected shape. Qwen
// sometimes:
//   - drops the ## before headings
//   - puts ** only at the end of labels ("Source**: x" instead of "**Source**: x")
//   - drops the ** entirely
//   - keeps numbered / bullet prefixes in the wrong place
//
// This function normalizes all of that. Idempotent: already-clean
// reports pass through unchanged.
// normalizeReport forces the report into the expected shape. Qwen
// sometimes:
//   - drops the ## before headings
//   - puts ** only at the end of labels ("Source**: x" instead of "**Source**: x")
//   - drops the ** entirely
//   - keeps numbered / bullet prefixes in the wrong place
//
// This function normalizes all of that. Idempotent: already-clean
// reports pass through unchanged.
func normalizeReport(s string) string {
	headings := map[string]string{
		"summary":         "Summary",
		"findings":        "Findings",
		"root cause":      "Root cause",
		"open questions":  "Open questions",
		"task":            "Task",
		"tool calls made": "Tool calls made",
		"result":          "Result",
		"verification":    "Verification",
		"issues":          "Issues",
	}

	labels := []string{"What", "Source", "Tool", "Query", "Input", "Result", "Relevance"}

	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, line)
			continue
		}

		// ── Step 1: strip ALL markdown decoration ──────────────
		// ReplaceAll handles every broken variant in one pass:
		//   "## Summary"     → "Summary"
		//   "**Source**: x"  → "Source: x"
		//   "Source**: x"    → "Source: x"
		//   "**Source** : x" → "Source : x"
		//   "Source : x"     → "Source : x"
		clean := trimmed
		clean = strings.ReplaceAll(clean, "##", "")
		clean = strings.ReplaceAll(clean, "#", "")
		clean = strings.ReplaceAll(clean, "**", "")
		clean = strings.TrimSpace(clean)

		// ── Step 2: extract prefix (number or bullet) ──────────
		prefix := ""
		if len(clean) >= 3 && clean[1] == '.' && clean[2] == ' ' &&
			clean[0] >= '0' && clean[0] <= '9' {
			prefix = clean[:3]
			clean = strings.TrimSpace(clean[3:])
		} else if strings.HasPrefix(clean, "- ") {
			prefix = "- "
			clean = strings.TrimSpace(clean[2:])
		}

		// ── Step 3: is it a heading? ───────────────────────────
		if canonical, ok := headings[strings.ToLower(clean)]; ok {
			out = append(out, "## "+canonical)
			continue
		}

		// ── Step 4: is it a label line? ────────────────────────
		handled := false
		for _, l := range labels {
			lower := strings.ToLower(clean)
			ll := strings.ToLower(l)
			for _, sep := range []string{":", " :"} {
				if strings.HasPrefix(lower, ll+sep) {
					rest := clean[len(l)+len(sep):]
					out = append(out, prefix+"**"+l+"**:"+rest)
					handled = true
					break
				}
			}
			if handled {
				break
			}
		}
		if handled {
			continue
		}

		// ── Step 5: plain content, keep as-is with prefix ─────
		out = append(out, prefix+clean)
	}

	return strings.Join(out, "\n")
}

// isStructuredReport returns true if the worker output already has the
// required report format. Case-insensitive so it works with either
// "## Summary" or "Summary".
func isStructuredReport(s string) bool {
	lower := strings.ToLower(s)

	// Investigator: Summary + Findings + Root cause/Confidence
	if strings.Contains(lower, "summary") &&
		strings.Contains(lower, "finding") &&
		(strings.Contains(lower, "root cause") || strings.Contains(lower, "confidence")) {
		return true
	}

	// Excel / Sadad: Task + Verification
	if strings.Contains(lower, "task") &&
		strings.Contains(lower, "verification") {
		return true
	}
	return false
}

func errorJSON(err error) string {
	payload, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(payload)
}

// delegateToolDef builds the single tool the leader can call.
func delegateToolDef(workers map[string]*Worker) ToolDefinition {
	names := make([]string, 0, len(workers))
	for n := range workers {
		names = append(names, n)
	}
	sort.Strings(names)

	var desc strings.Builder
	desc.WriteString("Delegate a specific task to a registered worker.\n\n")
	desc.WriteString("The worker runs the task using its own system prompt and MCP tools, ")
	desc.WriteString("and returns a final report. Returns a JSON object with worker_name and result.\n\n")
	desc.WriteString("Available workers:\n\n")
	for _, name := range names {
		d := strings.ReplaceAll(strings.TrimSpace(workers[name].description), "\n", " ")
		desc.WriteString(fmt.Sprintf("- **%s** — %s\n", name, d))
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"worker_name": map[string]any{
				"type":        "string",
				"enum":        names,
				"description": "Name of the registered worker. Must be one of the listed workers.",
			},
			"task": map[string]any{
				"type":        "string",
				"minLength":   1,
				"description": "A specific, actionable task for the worker.",
			},
		},
		"required":             []string{"worker_name", "task"},
		"additionalProperties": false,
	}
	raw, _ := json.Marshal(schema)

	return ToolDefinition{
		Type: "function",
		Function: FunctionSchema{
			Name:        delegateToolName,
			Description: desc.String(),
			Parameters:  raw,
		},
	}
}
