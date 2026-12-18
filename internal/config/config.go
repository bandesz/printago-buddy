// Package config loads and validates the application configuration from environment variables.
package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

const (
	defaultWebPort             = 8889
	defaultSmartQueueStateFile = "/data/smart-queue.json"
)

// Config holds the application configuration loaded from environment variables.
type Config struct {
	APIKey              string
	StoreID             string
	WebPort             int
	SmartQueueStateFile string
	HomeAssistantURL    string
	HomeAssistantToken  string
}

// Load reads configuration from environment variables and validates that all
// required values are present.
func Load() (*Config, error) {
	webPort := defaultWebPort
	if p := os.Getenv("WEB_PORT"); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			webPort = n
		}
	}

	stateFile := defaultSmartQueueStateFile
	if p := os.Getenv("SMART_QUEUE_STATE_FILE"); p != "" {
		stateFile = p
	}

	cfg := &Config{
		APIKey:              os.Getenv("PRINTAGO_API_KEY"),
		StoreID:             os.Getenv("PRINTAGO_STORE_ID"),
		WebPort:             webPort,
		SmartQueueStateFile: stateFile,
		HomeAssistantURL:    strings.TrimSpace(os.Getenv("HOME_ASSISTANT_URL")),
		HomeAssistantToken:  strings.TrimSpace(os.Getenv("HOME_ASSISTANT_TOKEN")),
	}

	if cfg.APIKey == "" {
		return nil, errors.New("PRINTAGO_API_KEY environment variable is required")
	}
	if cfg.StoreID == "" {
		return nil, errors.New("PRINTAGO_STORE_ID environment variable is required")
	}

	return cfg, nil
}
