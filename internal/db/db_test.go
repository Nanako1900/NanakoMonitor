package db

import (
	"context"
	"database/sql"
	"os"
	"reflect"
	"strings"
	"testing"
)

var expectedTables = []string{
	"machines",
	"metrics_1h",
	"metrics_30s",
	"metrics_5m",
	"ping_1h",
	"ping_1m",
	"ping_5m",
	"ping_target_machines",
	"ping_targets",
	"schema_migrations",
	"sessions",
	"system_meta",
}

var expectedIndexes = []string{
	"idx_machines_public_sort",
	"idx_ping_target_machines_machine",
	"idx_ping_targets_sort",
	"idx_sessions_expires_at",
}

func TestOpenCreatesSchemaPragmasAndPersistsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	store, err := Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if info, err := os.Stat(store.BackupsDir); err != nil || !info.IsDir() {
		t.Fatalf("expected backups directory %q to exist: err=%v", store.BackupsDir, err)
	}

	assertPragmas(t, ctx, store.Writer, "writer")
	assertPragmas(t, ctx, store.Reader, "reader")

	gotTables := listObjects(t, ctx, store.Reader, "table")
	if !reflect.DeepEqual(gotTables, expectedTables) {
		t.Fatalf("tables = %v, want %v", gotTables, expectedTables)
	}

	gotIndexes := listObjects(t, ctx, store.Reader, "index")
	if !reflect.DeepEqual(gotIndexes, expectedIndexes) {
		t.Fatalf("indexes = %v, want %v", gotIndexes, expectedIndexes)
	}

	// Verify reader pool strictly rejects write operations.
	if _, err := store.Reader.ExecContext(ctx, "INSERT INTO system_meta (key, value, updated_at) VALUES ('ro_test', '1', 1)"); err == nil {
		t.Fatal("expected reader pool to reject writes, got nil error")
	}

	// Verify foreign key cascade & CHECK constraints + persistence across Close/Open.
	keyHash := strings.Repeat("a", 64)
	if _, err := store.Writer.ExecContext(ctx, `
		INSERT INTO machines (id, name, key_hash, key_rotated_at, created_at, updated_at)
		VALUES ('m-1', '东京-01', ?, 1000, 1000, 1000)`, keyHash); err != nil {
		t.Fatalf("insert machine: %v", err)
	}
	if _, err := store.Writer.ExecContext(ctx, `
		INSERT INTO ping_targets (id, name, type, address, port, scope, created_at, updated_at)
		VALUES ('t-1', '广州电信', 'icmp', '202.96.128.86', NULL, 'selected', 1000, 1000)`); err != nil {
		t.Fatalf("insert ping_target: %v", err)
	}
	if _, err := store.Writer.ExecContext(ctx, `
		INSERT INTO ping_target_machines (target_id, machine_id) VALUES ('t-1', 'm-1')`); err != nil {
		t.Fatalf("insert ping_target_machines: %v", err)
	}

	// Invalid ICMP target with port must be rejected by CHECK constraint.
	if _, err := store.Writer.ExecContext(ctx, `
		INSERT INTO ping_targets (id, name, type, address, port, scope, created_at, updated_at)
		VALUES ('t-bad', '错误目标', 'icmp', '1.1.1.1', 80, 'all', 1000, 1000)`); err == nil {
		t.Fatal("expected CHECK constraint failure for icmp target with non-null port")
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Re-open against the same dataDir (AC-48 persistence & idempotent migrations).
	reopened, err := Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("re-Open failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	var name string
	if err := reopened.Reader.QueryRowContext(ctx, "SELECT name FROM machines WHERE id = 'm-1'").Scan(&name); err != nil {
		t.Fatalf("persisted machine missing after reopen: %v", err)
	}
	if name != "东京-01" {
		t.Fatalf("persisted machine name = %q, want 东京-01", name)
	}

	// Verify ON DELETE CASCADE works on reopened connection (proves foreign_keys = ON).
	if _, err := reopened.Writer.ExecContext(ctx, "DELETE FROM machines WHERE id = 'm-1'"); err != nil {
		t.Fatalf("delete machine: %v", err)
	}
	var linked int
	if err := reopened.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM ping_target_machines WHERE machine_id = 'm-1'").Scan(&linked); err != nil {
		t.Fatalf("count ping_target_machines: %v", err)
	}
	if linked != 0 {
		t.Fatalf("expected ON DELETE CASCADE to remove ping_target_machines row, count=%d", linked)
	}
}

func assertPragmas(t *testing.T, ctx context.Context, pool *sql.DB, label string) {
	t.Helper()

	var journalMode string
	if err := pool.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("%s PRAGMA journal_mode: %v", label, err)
	}
	if strings.ToLower(journalMode) != "wal" {
		t.Fatalf("%s journal_mode = %q, want wal", label, journalMode)
	}

	var foreignKeys int
	if err := pool.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("%s PRAGMA foreign_keys: %v", label, err)
	}
	if foreignKeys != 1 {
		t.Fatalf("%s foreign_keys = %d, want 1", label, foreignKeys)
	}

	var busyTimeout int
	if err := pool.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("%s PRAGMA busy_timeout: %v", label, err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("%s busy_timeout = %d, want 5000", label, busyTimeout)
	}

	var synchronous int
	if err := pool.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatalf("%s PRAGMA synchronous: %v", label, err)
	}
	// NORMAL is 1 in SQLite.
	if synchronous != 1 {
		t.Fatalf("%s synchronous = %d, want 1 (NORMAL)", label, synchronous)
	}

	var tempStore int
	if err := pool.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&tempStore); err != nil {
		t.Fatalf("%s PRAGMA temp_store: %v", label, err)
	}
	// MEMORY is 2 in SQLite.
	if tempStore != 2 {
		t.Fatalf("%s temp_store = %d, want 2 (MEMORY)", label, tempStore)
	}
}

func listObjects(t *testing.T, ctx context.Context, pool *sql.DB, objType string) []string {
	t.Helper()
	rows, err := pool.QueryContext(ctx, `
		SELECT name FROM sqlite_master
		WHERE type = ? AND name NOT LIKE 'sqlite_%'
		ORDER BY name ASC`, objType)
	if err != nil {
		t.Fatalf("query sqlite_master (%s): %v", objType, err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan sqlite_master (%s): %v", objType, err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sqlite_master (%s): %v", objType, err)
	}
	return out
}
