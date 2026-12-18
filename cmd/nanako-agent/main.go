package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "print nanako-agent version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Version)
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("nanako-agent skeleton entrypoint (implementation scheduled for NNK-14)",
		slog.String("version", version.Version),
	)
}
