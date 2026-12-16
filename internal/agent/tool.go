package agent

import (
	"context"
	"encoding/json"
)

// ToolSet is what an agent (leader or worker) sees as its available tools.
type ToolSet interface {
	Defs() []ToolDefinition
	Call(ctx context.Context, name string, args json.RawMessage) (string, error)
	Close() error
}