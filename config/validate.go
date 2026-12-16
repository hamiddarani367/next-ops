package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Validate checks the configuration for required and consistent values.
func (c *Config) Validate() error {
	var errs []error

	// ---- App ----------------------------------------------------------
	if strings.TrimSpace(c.App.Name) == "" {
		errs = append(errs, errors.New("app.name is required"))
	}
	if c.App.Port <= 0 || c.App.Port > 65535 {
		errs = append(errs, fmt.Errorf("app.port must be 1..65535, got %d", c.App.Port))
	}

	// ---- LLM ----------------------------------------------------------
	if strings.TrimSpace(c.LLM.BaseURL) == "" {
		errs = append(errs, errors.New("llm.base_url is required"))
	} else if _, err := url.ParseRequestURI(c.LLM.BaseURL); err != nil {
		errs = append(errs, fmt.Errorf("llm.base_url invalid: %w", err))
	}
	if strings.TrimSpace(c.LLM.APIKey) == "" {
		errs = append(errs, errors.New("llm.api_key is required (set NEXTOPS_LLM__API_KEY)"))
	}
	if strings.TrimSpace(c.LLM.Model) == "" {
		errs = append(errs, errors.New("llm.model is required"))
	}
	if c.LLM.Timeout <= 0 {
		errs = append(errs, errors.New("llm.timeout must be positive"))
	}

	// ---- Leader -------------------------------------------------------
	if strings.TrimSpace(c.Leader.Name) == "" {
		errs = append(errs, errors.New("leader.name is required"))
	}
	if c.Leader.MaxIterations <= 0 {
		errs = append(errs, errors.New("leader.max_iterations must be positive"))
	}

	// ---- Workers & MCP servers ---------------------------------------
	workerNames := make(map[string]struct{}, len(c.Workers))

	for i, w := range c.Workers {
		p := fmt.Sprintf("workers[%d]", i)

		if strings.TrimSpace(w.Name) == "" {
			errs = append(errs, fmt.Errorf("%s.name is required", p))
			continue
		}
		if _, dup := workerNames[w.Name]; dup {
			errs = append(errs, fmt.Errorf("%s.name %q duplicated", p, w.Name))
		}
		workerNames[w.Name] = struct{}{}

		if strings.TrimSpace(w.Description) == "" {
			errs = append(errs, fmt.Errorf("%s.description is required", p))
		}
		if len(w.MCPServers) == 0 {
			errs = append(errs, fmt.Errorf("%s.mcp_servers must contain at least one server", p))
		}

		mcpNames := make(map[string]struct{}, len(w.MCPServers))
		for j, s := range w.MCPServers {
			sp := fmt.Sprintf("%s.mcp_servers[%d]", p, j)

			if strings.TrimSpace(s.Name) == "" {
				errs = append(errs, fmt.Errorf("%s.name is required", sp))
				continue
			}
			if _, dup := mcpNames[s.Name]; dup {
				errs = append(errs, fmt.Errorf("%s.name %q duplicated in worker", sp, s.Name))
			}
			mcpNames[s.Name] = struct{}{}

			if strings.TrimSpace(s.URL) == "" {
				errs = append(errs, fmt.Errorf("%s.url is required", sp))
			} else if _, err := url.ParseRequestURI(s.URL); err != nil {
				errs = append(errs, fmt.Errorf("%s.url invalid: %w", sp, err))
			}
			if s.Timeout <= 0 {
				errs = append(errs, fmt.Errorf("%s.timeout must be positive", sp))
			}
			if len(s.AllowedTools) == 0 {
				errs = append(errs, fmt.Errorf("%s.allowed_tools must contain at least one tool", sp))
			}

			// ApprovalRequiredTools must be a subset of AllowedTools
			for _, tool := range s.ApprovalRequiredTools {
				if !slices.Contains(s.AllowedTools, tool) {
					errs = append(errs, fmt.Errorf(
						"%s.approval_required_tools: %q is not in allowed_tools", sp, tool))
				}
			}
		}
	}

	// ---- Database -----------------------------------------------------
	if strings.TrimSpace(c.Database.Postgres.Host) == "" {
		errs = append(errs, errors.New("database.postgres.host is required"))
	}
	if c.Database.Postgres.Port <= 0 || c.Database.Postgres.Port > 65535 {
		errs = append(errs, fmt.Errorf(
			"database.postgres.port must be 1..65535, got %d", c.Database.Postgres.Port))
	}
	if strings.TrimSpace(c.Database.Postgres.User) == "" {
		errs = append(errs, errors.New("database.postgres.user is required"))
	}
	if strings.TrimSpace(c.Database.Postgres.Database) == "" {
		errs = append(errs, errors.New("database.postgres.database is required"))
	}

	return errors.Join(errs...)
}