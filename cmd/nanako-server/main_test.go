package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
)

func TestRunSeedCommand(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "monitor.db")

	var out bytes.Buffer
	err := runSeedCommand([]string{
		"--db", dbPath,
		"--machines", "2",
		"--targets", "3",
		"--days", "2",
		"--include-expired",
	}, &out)
	if err != nil {
		t.Fatalf("runSeedCommand: %v", err)
	}
	if !strings.Contains(out.String(), "Seed complete") {
		t.Fatalf("unexpected seed output: %s", out.String())
	}

	store, err := db.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	var machineCount, targetCount, m30Count, p1mCount int
	_ = store.Reader.QueryRow("SELECT COUNT(*) FROM machines").Scan(&machineCount)
	_ = store.Reader.QueryRow("SELECT COUNT(*) FROM ping_targets").Scan(&targetCount)
	_ = store.Reader.QueryRow("SELECT COUNT(*) FROM metrics_30s").Scan(&m30Count)
	_ = store.Reader.QueryRow("SELECT COUNT(*) FROM ping_1m").Scan(&p1mCount)

	if machineCount != 2 || targetCount != 3 || m30Count == 0 || p1mCount == 0 {
		t.Fatalf("seeded counts = machines:%d targets:%d m30:%d p1m:%d",
			machineCount, targetCount, m30Count, p1mCount)
	}
}

func TestRunSeedCommandRejectsPositionalArgs(t *testing.T) {
	var out bytes.Buffer
	err := runSeedCommand([]string{"--machines", "1", "extra-arg"}, &out)
	if err == nil || !strings.Contains(err.Error(), "unexpected positional arguments") {
		t.Fatalf("expected positional argument error, got %v", err)
	}
}
