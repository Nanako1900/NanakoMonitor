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

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/config"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
	"github.com/Nanako1900/NanakoMonitor/web"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(logger); err != nil {
		logger.Error("nanako-server exited with error", slog.Any("error", err))
		os.Exit(1)
	}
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

	machinesSvc, err := machines.NewService(machines.Config{
		PublicURL:           cfg.PublicURL,
		PanelVersion:        version.Version,
		AgentReleaseVersion: cfg.AgentReleaseVersion,
		TrustedProxies:      cfg.TrustedProxies,
		SessionValidator:    authSvc.IsSessionValid,
	}, store, logger)
	if err != nil {
		return fmt.Errorf("initialize machines service: %w", err)
	}
	defer machinesSvc.Close()

	if err := machinesSvc.ResumePendingDeletions(ctx); err != nil {
		return fmt.Errorf("resume pending machine deletions: %w", err)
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
			server.WithAdminRoutes(machinesSvc.RegisterAdminRoutes),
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
			return fmt.Errorf("graceful shutdown: %w", shutdownErr)
		}
		return <-errCh
	}
}
