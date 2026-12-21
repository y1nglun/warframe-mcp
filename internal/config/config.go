package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type AlecaFrameConfig struct {
	UserHash    string `json:"userHash"`
	PublicToken string `json:"publicToken"`
}

type CacheConfig struct {
	WorldStateTTL int `json:"worldStateTTL"`
	MarketDataTTL int `json:"marketDataTTL"`
}

type Config struct {
	AlecaFrame AlecaFrameConfig `json:"alecaframe"`
	Cache      CacheConfig      `json:"cache"`
}

// HasAlecaFrame reports whether AlecaFrame public API credentials are configured.
func (c *Config) HasAlecaFrame() bool {
	if c == nil {
		return false
	}
	return c.AlecaFrame.UserHash != "" && c.AlecaFrame.PublicToken != ""
}

// DefaultConfig returns sensible defaults when no config.json is present.
func DefaultConfig() *Config {
	return &Config{
		Cache: CacheConfig{
			WorldStateTTL: 300,
			MarketDataTTL: 600,
		},
	}
}

// Load searches, in order: the directory containing the running binary,
// ~/.config/warframe-mcp/config.json, then /etc/warframe-mcp/config.json.
// If no config.json exists, DefaultConfig is returned so the server works
// out of the box without requiring AlecaFrame credentials.
func Load() (*Config, error) {
	paths := candidatePaths()

	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		cfg := DefaultConfig()
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parsing config at %s: %w", p, err)
		}
		if cfg.Cache.WorldStateTTL <= 0 {
			cfg.Cache.WorldStateTTL = 300
		}
		if cfg.Cache.MarketDataTTL <= 0 {
			cfg.Cache.MarketDataTTL = 600
		}
		return cfg, nil
	}
	return DefaultConfig(), nil
}

func candidatePaths() []string {
	var paths []string
	if exe, err := os.Executable(); err == nil {
		paths = append(paths, filepath.Join(filepath.Dir(exe), "config.json"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".config", "warframe-mcp", "config.json"))
	}
	paths = append(paths, filepath.Join(string(filepath.Separator), "etc", "warframe-mcp", "config.json"))
	return paths
}
