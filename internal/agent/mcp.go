package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"next-ops/config"
)

// MCPToolSet exposes the tools of several MCP servers as one ToolSet.
// Tool names are namespaced as "<server>__<tool>" so they never collide.
type MCPToolSet struct {
	conns []*mcpConn
}

type mcpConn struct {
	cfg    config.MCPServer
	client *client.Client
	tools  []mcp.Tool // already filtered by AllowedTools + ReadOnlyOnly
}

func NewMCPToolSet(ctx context.Context, servers []config.MCPServer) (*MCPToolSet, error) {
	ts := &MCPToolSet{}
	for _, cfg := range servers {
		conn, err := dialMCP(ctx, cfg)
		if err != nil {
			_ = ts.Close()
			return nil, fmt.Errorf("mcp %q: %w", cfg.Name, err)
		}
		ts.conns = append(ts.conns, conn)
	}
	return ts, nil
}

func dialMCP(ctx context.Context, cfg config.MCPServer) (*mcpConn, error) {
	opts := []transport.StreamableHTTPCOption{
		transport.WithHTTPTimeout(cfg.Timeout),
	}
	if len(cfg.Headers) > 0 {
		opts = append(opts, transport.WithHTTPHeaders(cfg.Headers))
	}

	tr, err := transport.NewStreamableHTTP(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("transport: %w", err)
	}

	c := client.NewClient(tr)
	if err := c.Start(ctx); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "nextops", Version: "0.1.0"}
	if _, err := c.Initialize(ctx, initReq); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("initialize: %w", err)
	}

	res, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("list tools: %w", err)
	}

	tools := filterTools(cfg, res.Tools)
	return &mcpConn{cfg: cfg, client: c, tools: tools}, nil
}

// filterTools enforces both AllowedTools and ReadOnlyOnly.
//
// A tool is exposed to the model only if:
//   - its name is in AllowedTools (or AllowedTools is empty = allow all), AND
//   - if ReadOnlyOnly is true, the tool's annotation marks it as read-only.
func filterTools(cfg config.MCPServer, discovered []mcp.Tool) []mcp.Tool {
	allowed := make(map[string]bool, len(cfg.AllowedTools))
	for _, t := range cfg.AllowedTools {
		allowed[t] = true
	}

	var out []mcp.Tool
	for _, t := range discovered {
		if len(cfg.AllowedTools) > 0 && !allowed[t.Name] {
			continue
		}
		if cfg.ReadOnlyOnly && !isReadOnly(&t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func isReadOnly(t *mcp.Tool) bool {
	if t.Annotations.ReadOnlyHint == nil {
		return false
	}
	return *t.Annotations.ReadOnlyHint
}

func (ts *MCPToolSet) Defs() []ToolDefinition {
	var defs []ToolDefinition
	for _, conn := range ts.conns {
		for _, t := range conn.tools {
			schema, err := json.Marshal(t.InputSchema)
			if err != nil {
				continue
			}
			desc := t.Description
			if conn.cfg.ContextHint != "" {
				desc = "[" + conn.cfg.ContextHint + "] " + desc
			}
			defs = append(defs, ToolDefinition{
				Type: "function",
				Function: FunctionSchema{
					Name:        conn.cfg.Name + "__" + t.Name,
					Description: desc,
					Parameters:  schema,
				},
			})
		}
	}
	return defs
}

func (ts *MCPToolSet) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	parts := strings.SplitN(name, "__", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid tool name %q (expected server__tool)", name)
	}
	server, tool := parts[0], parts[1]

	var conn *mcpConn
	for _, c := range ts.conns {
		if c.cfg.Name == server {
			conn = c
			break
		}
	}
	if conn == nil {
		return "", fmt.Errorf("unknown MCP server %q", server)
	}

	// Second layer of defense: even if the model hallucinated a name,
	// refuse anything that isn't in the filtered set.
	if !toolExists(conn.tools, tool) {
		return "", fmt.Errorf("tool %q not available on server %q", tool, server)
	}

	var argMap map[string]any
	if len(args) > 0 {
		if err := json.Unmarshal(args, &argMap); err != nil {
			return "", fmt.Errorf("parse args: %w", err)
		}
	}

	// Log the incoming call: which server, which tool, what args.
	argsPreview := string(args)
	if len(argsPreview) > 300 {
		argsPreview = argsPreview[:300] + "..."
	}
	fmt.Printf("[DEBUG] tool CALL   %s__%s args=%s\n", server, tool, argsPreview)

	req := mcp.CallToolRequest{}
	req.Params.Name = tool
	req.Params.Arguments = argMap

	callStart := time.Now()
	res, err := conn.client.CallTool(ctx, req)
	callDur := time.Since(callStart)

	if err != nil {
		fmt.Printf("[DEBUG] tool ERR    %s__%s after %s: %v\n", server, tool, callDur, err)
		return "", err
	}

	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(mcp.TextContent); ok {
			b.WriteString(t.Text)
			b.WriteString("\n")
		}
	}

	result := b.String()

	// Log the actual tool output so we can verify what the model saw.
	resultPreview := result
	if len(resultPreview) > 500 {
		resultPreview = resultPreview[:500] + "...(truncated)"
	}
	fmt.Printf("[DEBUG] tool OK     %s__%s after %s bytes=%d isError=%v\n",
		server, tool, callDur, len(result), res.IsError)
	fmt.Printf("[DEBUG] tool RESULT %s__%s: %s\n", server, tool, resultPreview)

	if res.IsError {
		return "", fmt.Errorf("tool error: %s", result)
	}
	return result, nil
}

func toolExists(tools []mcp.Tool, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (ts *MCPToolSet) Close() error {
	for _, conn := range ts.conns {
		if conn.client != nil {
			_ = conn.client.Close()
		}
	}
	return nil
}
