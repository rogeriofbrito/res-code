// Package config loads and validates the process configuration from the
// environment (see spec §7).
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultAllowedExperiments = "pod-delete,pod-cpu-hog,pod-memory-hog,network-loss"

// Config is the validated configuration for the server or the conciliator.
// Litmus credentials are only loaded (and required) by the conciliator.
type Config struct {
	DatabaseURL string
	DBMaxConns  int32

	HTTPAddr      string
	HealthAddr    string
	LogLevel      slog.Level
	ShutdownGrace time.Duration

	PollInterval     time.Duration
	ReconcileTimeout time.Duration

	LitmusEndpoint            string
	LitmusAuthMode            string
	LitmusAccessToken         string
	LitmusAuthEndpoint        string
	LitmusUsername            string
	LitmusPassword            string
	LitmusProjectID           string
	LitmusInfraID             string
	LitmusChaosServiceAccount string
	LitmusTimeout             time.Duration
	LitmusAllowedExperiments  map[string]struct{}
}

// LoadServer loads the configuration used by the HTTP server. The server only
// persists requests, so Litmus credentials are not required.
func LoadServer() (*Config, error) {
	c, err := loadCommon()
	if err != nil {
		return nil, err
	}
	return c, c.validateCommon()
}

// LoadConciliator loads the full configuration used by the conciliator,
// including the Litmus connection.
func LoadConciliator() (*Config, error) {
	c, err := loadCommon()
	if err != nil {
		return nil, err
	}
	if err := c.loadLitmus(); err != nil {
		return nil, err
	}
	if err := c.validateCommon(); err != nil {
		return nil, err
	}
	return c, c.validateLitmus()
}

func loadCommon() (*Config, error) {
	c := &Config{
		LitmusAuthMode:            "static_token",
		LitmusChaosServiceAccount: "litmus-admin",
		DBMaxConns:                10,
		HTTPAddr:                  ":8080",
		HealthAddr:                ":8081",
		LogLevel:                  slog.LevelInfo,
		ShutdownGrace:             30 * time.Second,
		PollInterval:              2 * time.Second,
		ReconcileTimeout:          30 * time.Second,
		LitmusTimeout:             15 * time.Second,
	}

	var err error
	if c.DatabaseURL, err = required("DATABASE_URL"); err != nil {
		return nil, err
	}
	if c.DBMaxConns, err = int32Env("DB_MAX_CONNS", c.DBMaxConns); err != nil {
		return nil, err
	}
	if c.HTTPAddr, err = nonEmptyEnv("HTTP_ADDR", c.HTTPAddr); err != nil {
		return nil, err
	}
	if c.HealthAddr, err = nonEmptyEnv("HEALTH_ADDR", c.HealthAddr); err != nil {
		return nil, err
	}
	if c.LogLevel, err = logLevelEnv("LOG_LEVEL", c.LogLevel); err != nil {
		return nil, err
	}
	if c.ShutdownGrace, err = durationEnv("SHUTDOWN_GRACE", c.ShutdownGrace); err != nil {
		return nil, err
	}

	allowed := os.Getenv("LITMUS_ALLOWED_EXPERIMENTS")
	if allowed == "" {
		allowed = defaultAllowedExperiments
	}
	c.LitmusAllowedExperiments = make(map[string]struct{})
	for _, name := range strings.Split(allowed, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		c.LitmusAllowedExperiments[name] = struct{}{}
	}
	return c, nil
}

func (c *Config) loadLitmus() error {
	var err error
	if c.LitmusEndpoint, err = required("LITMUS_ENDPOINT"); err != nil {
		return err
	}
	if c.LitmusProjectID, err = required("LITMUS_PROJECT_ID"); err != nil {
		return err
	}
	if c.LitmusInfraID, err = required("LITMUS_INFRA_ID"); err != nil {
		return err
	}
	if c.PollInterval, err = durationEnv("POLL_INTERVAL", c.PollInterval); err != nil {
		return err
	}
	if c.ReconcileTimeout, err = durationEnv("RECONCILE_TIMEOUT", c.ReconcileTimeout); err != nil {
		return err
	}
	if c.LitmusAuthMode, err = nonEmptyEnv("LITMUS_AUTH_MODE", c.LitmusAuthMode); err != nil {
		return err
	}
	if c.LitmusChaosServiceAccount, err = nonEmptyEnv("LITMUS_CHAOS_SERVICE_ACCOUNT", c.LitmusChaosServiceAccount); err != nil {
		return err
	}
	if c.LitmusTimeout, err = durationEnv("LITMUS_TIMEOUT", c.LitmusTimeout); err != nil {
		return err
	}
	c.LitmusAccessToken = os.Getenv("LITMUS_ACCESS_TOKEN")
	c.LitmusAuthEndpoint = os.Getenv("LITMUS_AUTH_ENDPOINT")
	c.LitmusUsername = os.Getenv("LITMUS_USERNAME")
	c.LitmusPassword = os.Getenv("LITMUS_PASSWORD")
	return nil
}

func (c *Config) validateCommon() error {
	if c.DBMaxConns < 1 {
		return fmt.Errorf("DB_MAX_CONNS must be greater than zero")
	}
	if c.ShutdownGrace <= 0 {
		return fmt.Errorf("SHUTDOWN_GRACE must be greater than zero")
	}
	if len(c.LitmusAllowedExperiments) == 0 {
		return fmt.Errorf("LITMUS_ALLOWED_EXPERIMENTS must contain at least one experiment")
	}
	return nil
}

func (c *Config) validateLitmus() error {
	if c.PollInterval <= 0 {
		return fmt.Errorf("POLL_INTERVAL must be greater than zero")
	}
	if c.ReconcileTimeout <= 0 {
		return fmt.Errorf("RECONCILE_TIMEOUT must be greater than zero")
	}
	if c.LitmusTimeout <= 0 {
		return fmt.Errorf("LITMUS_TIMEOUT must be greater than zero")
	}
	if c.ReconcileTimeout <= c.LitmusTimeout {
		return fmt.Errorf("RECONCILE_TIMEOUT (%s) must be greater than LITMUS_TIMEOUT (%s)",
			c.ReconcileTimeout, c.LitmusTimeout)
	}

	switch c.LitmusAuthMode {
	case "static_token":
		if c.LitmusAccessToken == "" {
			return fmt.Errorf("LITMUS_ACCESS_TOKEN is required when LITMUS_AUTH_MODE=static_token")
		}
	case "password":
		if c.LitmusAuthEndpoint == "" {
			return fmt.Errorf("LITMUS_AUTH_ENDPOINT is required when LITMUS_AUTH_MODE=password")
		}
		if c.LitmusUsername == "" || c.LitmusPassword == "" {
			return fmt.Errorf("LITMUS_USERNAME and LITMUS_PASSWORD are required when LITMUS_AUTH_MODE=password")
		}
	default:
		return fmt.Errorf("LITMUS_AUTH_MODE must be static_token or password, got %q", c.LitmusAuthMode)
	}
	return nil
}

func required(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return v, nil
}

func nonEmptyEnv(name, def string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	return v, nil
}

func int32Env(name string, def int32) (int32, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return int32(n), nil
}

func durationEnv(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be a Go duration: %w", name, err)
	}
	return d, nil
}

func logLevelEnv(name string, def slog.Level) (slog.Level, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	switch strings.ToLower(v) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("%s must be one of debug, info, warn, error", name)
	}
}
