package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"next-ops/config"
)

const defaultWorkerMaxIterations = 15

type Worker struct {
	name        string
	description string  // ← جدید
	prompt      string
	llm         *LLMClient
	tools       ToolSet
	maxIter     int
}

func NewWorker(ctx context.Context, cfg config.Worker, llmCfg config.LLM) (*Worker, error) {
	tools, err := NewMCPToolSet(ctx, cfg.MCPServers)
	if err != nil {
		return nil, fmt.Errorf("worker %q: %w", cfg.Name, err)
	}
	maxIter := cfg.MaxIters
	if maxIter <= 0 {
		maxIter = defaultWorkerMaxIterations
	}
	return &Worker{
		name:        cfg.Name,
		description: cfg.Description,  // ← جدید
		prompt:      cfg.SystemPrompt,
		llm:         NewLLMClient(llmCfg),
		tools:       tools,
		maxIter:     maxIter,
	}, nil
}

func (w *Worker) Name() string { return w.name }

func (w *Worker) Close() error { return w.tools.Close() }

// Run executes a one-shot task and returns the final text.
func (w *Worker) Run(ctx context.Context, task string) (string, error) {
	var out strings.Builder
	err := w.Stream(ctx, task, func(ev Event) error {
		if ev.Type == EventText {
			out.WriteString(ev.Text)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// Stream executes a one-shot task and emits events as it goes.
func (w *Worker) Stream(ctx context.Context, task string, on EventHandler) error {
	history := []Message{
		{Role: "system", Content: w.prompt},
		{Role: "user", Content: task},
	}
	return w.chat(ctx, history, on)
}

// Chat executes a conversation with full history. Used by /chat endpoint
// where the session keeps prior turns.
func (w *Worker) Chat(ctx context.Context, history []Message, on EventHandler) error {
	if len(history) == 0 || history[0].Role != "system" {
		history = append([]Message{{Role: "system", Content: w.prompt}}, history...)
	}
	return w.chat(ctx, history, on)
}

func (w *Worker) chat(ctx context.Context, messages []Message, on EventHandler) error {
	defs := w.tools.Defs()
	fmt.Printf("[DEBUG] worker %q: %d tools available\n", w.name, len(defs))
	for _, d := range defs {
		fmt.Printf("[DEBUG]   - %s\n", d.Function.Name)
	}
	for i := 0; i < w.maxIter; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		reply, err := w.llm.Chat(ctx, messages, defs)
		if err != nil {
			return fmt.Errorf("worker %q iteration %d: %w", w.name, i, err)
		}
		messages = append(messages, reply)

		// Pure text response — this is the final answer.
		if len(reply.ToolCalls) == 0 {
			if reply.Content != "" {
				if err := on(Event{Type: EventText, Text: reply.Content}); err != nil {
					return err
				}
			}
			return on(Event{Type: EventDone})
		}

		// Content before tool calls (e.g. "I'll check the pods now...")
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

			result, callErr := w.tools.Call(ctx, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
			status := "ok"
			if callErr != nil {
				status = "error"
				result = fmt.Sprintf(`{"error": %q}`, callErr.Error())
			}

			if err := on(Event{
				Type:     EventToolEnd,
				ToolName: tc.Function.Name,
				Status:   status,
			}); err != nil {
				return err
			}

			messages = append(messages, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    result,
			})
		}
	}

	return fmt.Errorf("worker %q hit max iterations (%d)", w.name, w.maxIter)
}
