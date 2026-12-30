// Command res-code runs the res-code server or conciliator.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rogeriofbrito/res-code/internal/api"
	"github.com/rogeriofbrito/res-code/internal/config"
	"github.com/rogeriofbrito/res-code/internal/health"
	"github.com/rogeriofbrito/res-code/internal/litmus"
	"github.com/rogeriofbrito/res-code/internal/reconcile"
	"github.com/rogeriofbrito/res-code/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "res-code:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return usageError()
	}
	switch os.Args[1] {
	case "server":
		return runServer()
	case "conciliator":
		return runConciliator()
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		return usageError()
	}
}

func runServer() error {
	cfg, err := config.LoadServer()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer st.Close()

	mux := http.NewServeMux()
	api.NewHandler(st, cfg.LitmusAllowedExperiments, logger).Register(mux)
	health.Register(mux)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	logger.Info("server.started", "addr", cfg.HTTPAddr)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("server.stopping")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
		logger.Warn("server.shutdown_forced", "error", err)
	}
	logger.Info("server.stopped")
	return nil
}

func runConciliator() error {
	cfg, err := config.LoadConciliator()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return err
	}
	defer st.Close()

	renderer, err := litmus.NewRenderer(cfg.LitmusInfraID, "litmus", cfg.LitmusChaosServiceAccount)
	if err != nil {
		return err
	}
	client := litmus.NewClient(litmus.ClientConfig{
		Endpoint:     cfg.LitmusEndpoint,
		AuthMode:     cfg.LitmusAuthMode,
		AccessToken:  cfg.LitmusAccessToken,
		AuthEndpoint: cfg.LitmusAuthEndpoint,
		Username:     cfg.LitmusUsername,
		Password:     cfg.LitmusPassword,
		ProjectID:    cfg.LitmusProjectID,
		InfraID:      cfg.LitmusInfraID,
		Timeout:      cfg.LitmusTimeout,
		Logger:       logger,
	})
	conciliator := reconcile.New(st, renderer, client, logger,
		cfg.PollInterval, cfg.ReconcileTimeout)

	healthSrv := newHealthServer(cfg.HealthAddr)
	healthErrCh := make(chan error, 1)
	go func() { healthErrCh <- healthSrv.ListenAndServe() }()
	logger.Info("conciliator.health.started", "addr", cfg.HealthAddr)

	done := make(chan error, 1)
	go func() { done <- conciliator.Run(ctx) }()
	logger.Info("conciliator.started",
		"poll_interval", cfg.PollInterval,
		"reconcile_timeout", cfg.ReconcileTimeout)

	var healthErr error
	select {
	case err := <-done:
		shutdownHTTP(healthSrv)
		return err
	case err := <-healthErrCh:
		if !errors.Is(err, http.ErrServerClosed) {
			healthErr = fmt.Errorf("health server: %w", err)
			logger.Error("conciliator.health.failed", "error", err)
		}
		stop()
		logger.Info("conciliator.stopping")
	case <-ctx.Done():
		logger.Info("conciliator.stopping")
	}

	select {
	case err := <-done:
		shutdownHTTP(healthSrv)
		if healthErr != nil {
			return healthErr
		}
		return err
	case <-time.After(cfg.ShutdownGrace):
		logger.Warn("conciliator.shutdown_timeout", "grace", cfg.ShutdownGrace)
		conciliator.CancelInflight()
		select {
		case err := <-done:
			shutdownHTTP(healthSrv)
			if healthErr != nil {
				return healthErr
			}
			return err
		case <-time.After(5 * time.Second):
			shutdownHTTP(healthSrv)
			if healthErr != nil {
				return healthErr
			}
			return errors.New("conciliator did not stop after shutdown grace")
		}
	}
}

func newHealthServer(addr string) *http.Server {
	mux := http.NewServeMux()
	health.Register(mux)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func shutdownHTTP(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

func newLogger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}

func usageError() error {
	printUsage()
	return errors.New("invalid command")
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `usage: res-code <command>

commands:
  server        run the HTTP server (POST /experiments)
  conciliator   run the reconciliation loop

configuration is read from the environment; for local development source
.env.local first (see spec/spec.md §7.1).`)
}
