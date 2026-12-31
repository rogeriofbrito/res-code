package config

import (
	"strings"
	"testing"
)

func setCommonEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/db?sslmode=disable")
	t.Setenv("DB_MAX_CONNS", "10")
	t.Setenv("HTTP_ADDR", ":8080")
	t.Setenv("HEALTH_ADDR", ":8081")
	t.Setenv("LOG_LEVEL", "info")
	t.Setenv("SHUTDOWN_GRACE", "30s")
	t.Setenv("LITMUS_ALLOWED_EXPERIMENTS", "pod-delete")
}

func setLitmusEnv(t *testing.T) {
	t.Helper()
	t.Setenv("LITMUS_ENDPOINT", "http://localhost:8185/api/query")
	t.Setenv("LITMUS_PROJECT_ID", "project")
	t.Setenv("LITMUS_INFRA_ID", "infra")
	t.Setenv("LITMUS_AUTH_MODE", "static_token")
	t.Setenv("LITMUS_ACCESS_TOKEN", "token")
	t.Setenv("LITMUS_CHAOS_SERVICE_ACCOUNT", "litmus-admin")
	t.Setenv("LITMUS_TIMEOUT", "15s")
	t.Setenv("POLL_INTERVAL", "2s")
	t.Setenv("RECONCILE_TIMEOUT", "30s")
}

func TestLoadServerDoesNotRequireLitmusCredentials(t *testing.T) {
	setCommonEnv(t)
	t.Setenv("LITMUS_ENDPOINT", "")
	t.Setenv("LITMUS_PROJECT_ID", "")
	t.Setenv("LITMUS_INFRA_ID", "")
	t.Setenv("LITMUS_ACCESS_TOKEN", "")

	cfg, err := LoadServer()
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if cfg.DatabaseURL == "" || cfg.HTTPAddr != ":8080" || cfg.HealthAddr != ":8081" {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if _, ok := cfg.LitmusAllowedExperiments["pod-delete"]; !ok {
		t.Error("allowlist not loaded")
	}
}

func TestHealthAddrOverride(t *testing.T) {
	setCommonEnv(t)
	t.Setenv("HEALTH_ADDR", ":9091")

	cfg, err := LoadServer()
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if cfg.HealthAddr != ":9091" {
		t.Errorf("HEALTH_ADDR = %q, want :9091", cfg.HealthAddr)
	}
}

func TestLoadConciliatorRequiresProjectID(t *testing.T) {
	setCommonEnv(t)
	setLitmusEnv(t)
	t.Setenv("LITMUS_PROJECT_ID", "")

	_, err := LoadConciliator()
	if err == nil || !strings.Contains(err.Error(), "LITMUS_PROJECT_ID is required") {
		t.Fatalf("error = %v, want missing LITMUS_PROJECT_ID", err)
	}
}

func TestLoadConciliatorValid(t *testing.T) {
	setCommonEnv(t)
	setLitmusEnv(t)

	cfg, err := LoadConciliator()
	if err != nil {
		t.Fatalf("LoadConciliator: %v", err)
	}
	if cfg.LitmusProjectID != "project" || cfg.LitmusInfraID != "infra" {
		t.Errorf("unexpected Litmus config: %+v", cfg)
	}
	if cfg.LitmusTimeout != 15e9 || cfg.ReconcileTimeout != 30e9 {
		t.Errorf("unexpected timeouts: %v / %v", cfg.LitmusTimeout, cfg.ReconcileTimeout)
	}
}

func TestReconcileTimeoutMustExceedLitmusTimeout(t *testing.T) {
	setCommonEnv(t)
	setLitmusEnv(t)
	t.Setenv("RECONCILE_TIMEOUT", "15s")
	t.Setenv("LITMUS_TIMEOUT", "15s")

	if _, err := LoadConciliator(); err == nil {
		t.Fatal("expected a timeout validation error")
	}
}
