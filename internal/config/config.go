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

// Load searches, in order: the directory containing the running binary,
// ~/.config/warframe-mcp/config.json, then /etc/warframe-mcp/config.json.
func Load() (*Config, error) {
	paths := candidatePaths()

	var tried []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			tried = append(tried, p)
			continue
		}
		var cfg Config
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("parsing config at %s: %w", p, err)
		}
		return &cfg, nil
	}
	return nil, fmt.Errorf("no config.json found, tried: %v", tried)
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
