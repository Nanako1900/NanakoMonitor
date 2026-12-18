package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Nanako1900/NanakoMonitor/internal/agent"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

func main() {
	var (
		showVersion  = flag.Bool("version", false, "print nanako-agent version and exit")
		serverURL    = flag.String("server", "", "panel base URL override (default: NANAKO_SERVER_URL)")
		envFile      = flag.String("env-file", "", "optional path to agent.env file (default: /etc/nanako-monitor/agent.env when env vars unset)")
		insecureHTTP = flag.Bool("insecure-http", false, "allow ws:// / http:// panel URL for local/CI testing only (AC-45)")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Version)
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := agent.LoadConfig(agent.LoadOptions{
		EnvFilePath:       *envFile,
		ServerURLOverride: *serverURL,
		InsecureHTTPFlag:  *insecureHTTP,
	})
	if err != nil {
		logger.Error("invalid agent configuration", slog.Any("error", err))
		os.Exit(1)
	}

	logger.Info("starting nanako-agent",
		slog.String("version", version.Version),
		slog.Any("config", cfg),
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	collector := agent.NewCollector(agent.CollectorOptions{
		AgentVersion: version.Version,
	})
	runner := agent.New(cfg, collector, logger)
	if err := runner.Run(ctx); err != nil {
		logger.Error("nanako-agent stopped with error", slog.Any("error", err))
		os.Exit(1)
	}

	logger.Info("nanako-agent stopped cleanly")
}
