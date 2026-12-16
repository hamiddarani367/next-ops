package config

import "time"

const (
	defaultMCPTimeout = 30 * time.Second
	defaultLLMTimeout = 120 * time.Second
)

// Default returns the default application configuration.
func Default() *Config {
	return &Config{
		App: App{
			Name: "nextops",
			Port: 8082,
		},
		LLM: LLM{
			BaseURL: "https://api.gapgpt.ir/v1",
			APIKey:  "set-llm-api-key", // set via NEXTOPS_LLM__API_KEY — do not commit secrets
			Model:   "gapgpt-qwen-3.5",
			Timeout: defaultLLMTimeout,
		},

		Leader: Leader{
			Name:          "nextops-leader",
			SystemPrompt:  LeaderSystemPrompt,
			MaxIterations: 10,
		},

		Workers: []Worker{
			// ── SADAD / IAM / INVESTIGATOR (read-only) ──────────
			//
			// ⚠️ READ-ONLY: only the read tools are in AllowedTools.
			//    No team_create, team_delete, team_add_member,
			//    user_create, add_holidays_bulk, etc.
			//    The whitelist is the enforcement — even if the model
			//    hallucinated a write tool name, MCPToolSet.Call would
			//    reject it because it's not in the filtered set.
			{
				Name:         "sadad-iam-investigator",
				Description:  SadadIAMInvestigatorDescription,
				SystemPrompt: SadadIAMInvestigatorSystemPrompt,

				MaxIters: 15,

				Capabilities: []string{
					"sadad-iam",
					"team-inspection", "team-members", "team-listing",
					"user-lookup", "user-listing",
					"holiday-listing", "holiday-filtering",
					"read-only",
				},

				MCPServers: []MCPServer{
					{
						Name:         "sadad-iam",
						URL:          "http://localhost:8081/mcp",
						Timeout:      defaultMCPTimeout,
						Headers:      map[string]string{"X-API-Token": "test"},
						ContextHint:  "Sadad IAM. Read-only: teams, users, memberships.",
						ReadOnlyOnly: false, // enforce read-only via AllowedTools whitelist

						AllowedTools: []string{
							// ONLY read operations. DO NOT add any of:
							//   team_create, team_update, team_delete,
							//   team_add_member, team_remove_member,
							//   team_set_members, user_create,
							//   user_update, user_delete,
							//   add_holidays_bulk
							"team_list", "team_get", "team_list_enabled",
							"team_list_members",
							"user_list", "user_get", "user_list_enabled",
						},
					},
				},
			},

			// ── SADAD / AI / INVESTIGATOR (multi-MCP SRE) ───────
			//
			// ⚠️ Docker is READ-ONLY via AllowedTools whitelist.
			//    Only list_containers, container_logs, container_stats,
			//    and list_images are exposed.
			{
				Name:        "sadad-ai-investigator",
				Description: SREInvestigatorDescription,
				SystemPrompt: BuildSREInvestigatorPrompt([]string{
					"prometheus-mcp",
					"docker-mcp",
					// "k8s-mcp",  // uncomment when K8s MCP URL is ready
					// "elk-mcp",  // uncomment when ELK MCP URL is ready
				}),

				MaxIters: 20,

				Capabilities: []string{
					"sadad-ai",
					"investigate", "sre", "rca",
					"prometheus", "promql", "metrics",
					"docker", "containers", "container-logs", "container-stats",
					"kubernetes", "pods", "events",
					"elk", "elasticsearch", "log-search",
					"correlation", "root-cause-analysis",
				},

				MCPServers: []MCPServer{
					// ── Prometheus ──────────────────────────────
					{
						Name:         "prometheus-mcp",
						URL:          "http://91.228.186.5:8085/mcp",
						Timeout:      defaultMCPTimeout,
						Headers:      map[string]string{},
						ReadOnlyOnly: true,
						ContextHint:  "Prometheus for the Sadad AI platform. Read-only. Use PromQL queries.",
						AllowedTools: []string{
							"health_check",
							"execute_query",
							"execute_range_query",
							"list_metrics",
							"get_metric_metadata",
							"get_targets",
						},
					},

					// ── Docker (READ-ONLY) ──────────────────────
					//
					// Only the 4 read tools are whitelisted. No
					// start/stop/restart/remove/exec/remove_image.
					{
						Name:    "docker-mcp",
						URL:     "http://91.228.186.5:8811/mcp",
						Timeout: defaultMCPTimeout,
						Headers: map[string]string{
							"Authorization": "Bearer <YOUR API KEY>",
						},
						ReadOnlyOnly: false,
						ContextHint:  "Docker daemon on the Sadad AI host. Read-only: containers, logs, stats, images.",
						AllowedTools: []string{
							"list_containers",
							"container_logs",
							"container_stats",
							"list_images",
						},
					},

					// ── Kubernetes (uncomment when URL is ready) ─
					// {
					// 	Name:         "k8s-mcp",
					// 	URL:          "http://k8s-mcp.internal:8001/mcp",
					// 	Timeout:      defaultMCPTimeout,
					// 	Headers:      map[string]string{},
					// 	ReadOnlyOnly: true,
					// 	ContextHint:  "Kubernetes cluster for the Sadad AI platform. Read-only.",
					// 	AllowedTools: []string{
					// 		"pods_list", "pods_get", "pods_log", "pods_top",
					// 		"resources_list", "resources_get",
					// 		"events_list", "namespaces_list",
					// 	},
					// },

					// ── ELK (uncomment when URL is ready) ────────
					// {
					// 	Name:         "elk-mcp",
					// 	URL:          "http://elk-mcp.internal:9200/mcp",
					// 	Timeout:      defaultMCPTimeout,
					// 	Headers:      map[string]string{},
					// 	ReadOnlyOnly: true,
					// 	ContextHint:  "Elasticsearch for AI application logs. Read-only.",
					// 	AllowedTools: []string{
					// 		"search", "list_indices", "get_index_mapping",
					// 	},
					// },
				},
			},
		},

		Security: Security{
			RequireApproval: true,
		},

		Database: Database{
			Postgres: Postgres{
				Host:            "localhost",
				Port:            5432,
				User:            "postgres",
				Password:        "postgres",
				Database:        "nextops",
				SSLMode:         "disable",
				TimeZone:        "Asia/Tehran",
				MaxIdleConns:    5,
				MaxOpenConns:    20,
				ConnMaxLifetime: 30 * time.Minute,
			},
		},
	}
}
