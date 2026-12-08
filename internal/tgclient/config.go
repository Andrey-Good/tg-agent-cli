package tgclient

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"tg-agent-cli/internal/store"
)

const (
	DefaultMaxTopicScanPages = 10
	DefaultMaxMediaBytes     = 50 * 1024 * 1024        // 50MB
	HardMaxMediaBytes        = 2 * 1024 * 1024 * 1024  // 2GB
	DefaultFloodPersistSec   = 15
)

// Config holds tunable operational limits loaded optionally from <stateDir>/config.json.
type Config struct {
	DialogsCacheTTLSec  int `json:"dialogs_cache_ttl_sec"`
	UsernameCacheTTLSec int `json:"username_cache_ttl_sec"`
	ResolveDailyBudget  int `json:"resolve_daily_budget"`
	MaxTopicScanPages   int `json:"max_topic_scan_pages"`
}

// DefaultConfig returns the frozen Rev-2 architectural defaults.
func DefaultConfig() Config {
	return Config{
		DialogsCacheTTLSec:  int(store.DefaultDialogsCacheTTL.Seconds()),
		UsernameCacheTTLSec: int(store.DefaultUsernameCacheTTL.Seconds()),
		ResolveDailyBudget:  store.DefaultResolveDailyBudget,
		MaxTopicScanPages:   DefaultMaxTopicScanPages,
	}
}

// LoadConfig reads optional <stateDir>/config.json, filling missing/zero fields with defaults.
func LoadConfig(stateDir string) Config {
	cfg := DefaultConfig()
	if stateDir == "" {
		return cfg
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "config.json"))
	if err != nil {
		return cfg
	}
	var disk Config
	if err := json.Unmarshal(raw, &disk); err != nil {
		return cfg
	}
	if disk.DialogsCacheTTLSec > 0 {
		cfg.DialogsCacheTTLSec = disk.DialogsCacheTTLSec
	}
	if disk.UsernameCacheTTLSec > 0 {
		cfg.UsernameCacheTTLSec = disk.UsernameCacheTTLSec
	}
	if disk.ResolveDailyBudget > 0 {
		cfg.ResolveDailyBudget = disk.ResolveDailyBudget
	}
	if disk.MaxTopicScanPages > 0 {
		cfg.MaxTopicScanPages = disk.MaxTopicScanPages
	}
	return cfg
}

func (c Config) DialogsTTL() time.Duration {
	if c.DialogsCacheTTLSec <= 0 {
		return store.DefaultDialogsCacheTTL
	}
	return time.Duration(c.DialogsCacheTTLSec) * time.Second
}

func (c Config) UsernameTTL() time.Duration {
	if c.UsernameCacheTTLSec <= 0 {
		return store.DefaultUsernameCacheTTL
	}
	return time.Duration(c.UsernameCacheTTLSec) * time.Second
}

func (c Config) ResolveBudget() int {
	if c.ResolveDailyBudget <= 0 {
		return store.DefaultResolveDailyBudget
	}
	return c.ResolveDailyBudget
}

func (c Config) TopicScanPages() int {
	if c.MaxTopicScanPages <= 0 {
		return DefaultMaxTopicScanPages
	}
	return c.MaxTopicScanPages
}
