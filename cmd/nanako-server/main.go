package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/config"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/history"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
	"github.com/Nanako1900/NanakoMonitor/web"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "seed" {
		if err := runSeedCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "nanako-server seed failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(logger); err != nil {
		logger.Error("nanako-server exited with error", slog.Any("error", err))
		os.Exit(1)
	}
}

func runSeedCommand(args []string, out io.Writer) error {
	defaultDataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if defaultDataDir == "" {
		defaultDataDir = "/data"
	}

	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := fs.String("db", filepath.Join(defaultDataDir, "monitor.db"), "SQLite database file path")
	numMachines := fs.Int("machines", 50, "number of simulated machines")
	numTargets := fs.Int("targets", 9, "number of simulated ping targets")
	numDays := fs.Int("days", 365, "number of days of 1h history to generate")
	includeExpired := fs.Bool("include-expired", false, "also insert expired rows before each tier's retention cutoff (AC-28)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	_, err := history.RunSeed(ctx, history.SeedOptions{
		DBPath:         *dbPath,
		Machines:       *numMachines,
		Targets:        *numTargets,
		Days:           *numDays,
		IncludeExpired: *includeExpired,
	}, out)
	return err
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return err
	}

	if len(cfg.AdminSubs) == 0 {
		logger.Warn("ADMIN_SUBS is empty; public pages remain available, but admin login is disabled")
	}
	if cfg.TestMode {
		logger.Warn("NANAKO_TEST_MODE is enabled; never enable this in production",
			slog.String("nanako_oauth_base_url", cfg.NanakoOAuthBaseURL),
		)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := db.Open(ctx, cfg.DataDir)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			logger.Error("close sqlite store", slog.Any("error", closeErr))
		}
	}()

	staticFS, err := web.DistFS()
	if err != nil {
		return fmt.Errorf("load embedded frontend assets: %w", err)
	}

	authSvc, err := auth.NewService(auth.Config{
		PublicURL:    cfg.PublicURL,
		OAuthBaseURL: cfg.NanakoOAuthBaseURL,
		ClientID:     cfg.NanakoClientID,
		ClientSecret: cfg.NanakoClientSecret,
		AdminSubs:    cfg.AdminSubs,
		PanelVersion: version.Version,
	}, store, logger)
	if err != nil {
		return fmt.Errorf("initialize auth service: %w", err)
	}

	historySvc, err := history.NewService(history.Config{}, store, logger)
	if err != nil {
		return fmt.Errorf("initialize history service: %w", err)
	}
	defer historySvc.Close()

	machinesSvc, err := machines.NewService(machines.Config{
		PublicURL:           cfg.PublicURL,
		PanelVersion:        version.Version,
		AgentReleaseVersion: cfg.AgentReleaseVersion,
		TrustedProxies:      cfg.TrustedProxies,
		SessionValidator:    authSvc.IsSessionValid,
		OnMetricsBatch:      historySvc.IngestMetricsBatch,
		OnPingBatch:         historySvc.IngestPingBatch,
	}, store, logger)
	if err != nil {
		return fmt.Errorf("initialize machines service: %w", err)
	}
	defer machinesSvc.Close()

	if err := machinesSvc.ResumePendingDeletions(ctx); err != nil {
		return fmt.Errorf("resume pending deletions: %w", err)
	}
	if err := machinesSvc.SeedPresetTargets(ctx); err != nil {
		return fmt.Errorf("seed preset ping targets: %w", err)
	}
	if err := historySvc.Start(ctx); err != nil {
		return fmt.Errorf("start history service: %w", err)
	}
	authSvc.SetOnSessionRevoked(machinesSvc.CloseAdminWSBySession)

	srv := &http.Server{
		Addr: fmt.Sprintf(":%d", cfg.Port),
		Handler: server.NewHandler(
			store,
			staticFS,
			logger,
			server.WithAuth(authSvc),
			server.WithPublicRoutes(machinesSvc.RegisterPublicRoutes),
			server.WithPublicRoutes(historySvc.RegisterPublicRoutes),
			server.WithAdminRoutes(machinesSvc.RegisterAdminRoutes),
			server.WithAdminRoutes(historySvc.RegisterAdminRoutes),
		),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting nanako-server",
			slog.String("version", version.Version),
			slog.Any("config", cfg),
		)
		if listenErr := srv.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
			errCh <- listenErr
			return
		}
		errCh <- nil
	}()

	select {
	case listenErr := <-errCh:
		return listenErr
	case <-ctx.Done():
		logger.Info("shutting down nanako-server")
		machinesSvc.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			historySvc.Close()
			return fmt.Errorf("graceful shutdown: %w", shutdownErr)
		}
		historySvc.Close()
		return <-errCh
	}
}
