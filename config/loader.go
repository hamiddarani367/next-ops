package config

import (
	"fmt"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
)

const defaultEnvPrefix = "NEXTOPS_"

// LoadOptions configures how Load assembles the configuration.
type LoadOptions struct {
	EnvPrefix string
}

// Load builds Config from struct defaults, overlaid with env vars.
//
//	NEXTOPS_APP__PORT=9090       → app.port
//	NEXTOPS_LLM__API_KEY=sk-xx   → llm.api_key
//	NEXTOPS_WORKERS__0__NAME=x   → workers[0].name (override only)
//
// Note: the Workers / MCP servers list is authored in Default(). Env vars
// can only override individual fields of existing entries; they cannot
// introduce new list entries. That's intentional — deployment-specific
// worker topology belongs in code.
func Load(opts LoadOptions) (*Config, error) {
	k := koanf.New(".")

	if err := k.Load(structs.Provider(*Default(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("load defaults: %w", err)
	}

	prefix := opts.EnvPrefix
	if prefix == "" {
		prefix = defaultEnvPrefix
	}
	if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}

	transform := func(key string) string {
		key = strings.TrimPrefix(key, prefix)
		key = strings.ToLower(key)
		return strings.ReplaceAll(key, "__", ".")
	}
	if err := k.Load(env.Provider(prefix, ".", transform), nil); err != nil {
		return nil, fmt.Errorf("load env: %w", err)
	}

	cfg := &Config{}
	err := k.UnmarshalWithConf("", cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			DecodeHook: mapstructure.StringToTimeDurationHookFunc(),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate: %w", err)
	}
	return cfg, nil
}