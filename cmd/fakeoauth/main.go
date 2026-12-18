//go:build testoauth

package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/testutil/fakeoauth"
)

func main() {
	var (
		addr           = flag.String("addr", "127.0.0.1:18080", "HTTP listen address for fake Nanako OAuth server")
		clientID       = flag.String("client-id", fakeoauth.DefaultTestClientID, "Expected OAuth client_id")
		clientSecret   = flag.String("client-secret", fakeoauth.DefaultTestClientSecret, "Expected OAuth client_secret")
		redirectURIs   = flag.String("redirect-uris", "http://localhost:8080/auth/callback,http://127.0.0.1:8080/auth/callback", "Comma-separated exact allowed redirect_uri values")
		manualMode     = flag.Bool("manual", false, "Render browser account picker page instead of auto-redirecting")
		defaultSub     = flag.String("default-sub", fakeoauth.AdminUUIDUser.Sub, "Default userinfo.sub in auto mode")
		defaultName    = flag.String("default-name", fakeoauth.AdminUUIDUser.Name, "Default userinfo.name in auto mode")
		defaultPicture = flag.String("default-picture", fakeoauth.AdminUUIDUser.Picture, "Default userinfo.picture in auto mode")
	)
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	var uris []string
	for _, item := range strings.Split(*redirectURIs, ",") {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" {
			uris = append(uris, trimmed)
		}
	}

	provider := fakeoauth.NewProvider(fakeoauth.Config{
		ClientID:     *clientID,
		ClientSecret: *clientSecret,
		RedirectURIs: uris,
		DefaultUser: fakeoauth.User{
			Sub:     *defaultSub,
			Name:    *defaultName,
			Picture: *defaultPicture,
		},
		ManualMode: *manualMode,
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           provider.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Warn("starting fakeoauth test server (TEST ONLY - never run in production)",
			slog.String("addr", *addr),
			slog.Bool("manual_mode", *manualMode),
			slog.Any("redirect_uris", uris),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("fakeoauth exited with error", slog.Any("error", err))
			os.Exit(1)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}
}
