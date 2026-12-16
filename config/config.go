package config

import "time"

// Config represents the complete application configuration.
type Config struct {
	App      App      `koanf:"app"`
	LLM      LLM      `koanf:"llm"`
	Leader   Leader   `koanf:"leader"`
	Workers  []Worker `koanf:"workers"`
	Security Security `koanf:"security"`
	Database Database `koanf:"database"`
}

// App contains application-level settings.
type App struct {
	Name string `koanf:"name"`
	Port int    `koanf:"port"`
}

// LLM contains shared language model settings.
type LLM struct {
	BaseURL string        `koanf:"base_url"`
	APIKey  string        `koanf:"api_key"`
	Model   string        `koanf:"model"`
	Timeout time.Duration `koanf:"timeout"`
}

// Leader contains the main orchestrator agent settings.
type Leader struct {
	Name          string `koanf:"name"`
	SystemPrompt  string `koanf:"system_prompt"`
	MaxIterations int    `koanf:"max_iterations"`
}

// Worker represents an independent sub-agent.
type Worker struct {
	Name         string      `koanf:"name"`
	Description  string      `koanf:"description"`
	Capabilities []string    `koanf:"capabilities"`
	SystemPrompt string      `koanf:"system_prompt"`
	MCPServers   []MCPServer `koanf:"mcp_servers"`
	MaxIters     int         `koanf:"max_iters"`
}

// MCPServer contains connection and access settings for one MCP server.
//
// Two lists control what the model may do here:
//
//	AllowedTools          — the verbs this worker is permitted to call
//	ApprovalRequiredTools — subset of AllowedTools that requires approval
//
// Validation enforces ApprovalRequiredTools ⊆ AllowedTools.
type MCPServer struct {
	Name                  string            `koanf:"name"`
	URL                   string            `koanf:"url"`
	Timeout               time.Duration     `koanf:"timeout"`
	Headers               map[string]string `koanf:"headers"`
	AllowedTools          []string          `koanf:"allowed_tools"`
	ApprovalRequiredTools []string          `koanf:"approval_required_tools"`
	ReadOnlyOnly          bool              `koanf:"read_only_only"`
	ContextHint           string            `koanf:"context_hint"`
}

// Security contains global safety switches.
//
// RequireApproval is the master switch: if false, per-MCP approvals are
// skipped entirely (useful in dev). If true, every tool listed in any
// MCP server's ApprovalRequiredTools will require approval.
type Security struct {
	RequireApproval bool `koanf:"require_approval"`
}

// Database contains database connection settings.
type Database struct {
	Postgres Postgres `koanf:"postgres"`
}

// Postgres contains PostgreSQL connection settings.
type Postgres struct {
	Host            string        `koanf:"host"`
	Port            int           `koanf:"port"`
	User            string        `koanf:"user"`
	Password        string        `koanf:"password"`
	Database        string        `koanf:"database"`
	SSLMode         string        `koanf:"ssl_mode"`
	TimeZone        string        `koanf:"time_zone"`
	MaxIdleConns    int           `koanf:"max_idle_conns"`
	MaxOpenConns    int           `koanf:"max_open_conns"`
	ConnMaxLifetime time.Duration `koanf:"conn_max_lifetime"`
}
