package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store manages the single-writer and concurrent-reader SQLite connection pools
// specified in docs/contracts/data-model.md §1.
type Store struct {
	Writer     *sql.DB
	Reader     *sql.DB
	DBPath     string
	BackupsDir string
}

// Open ensures dataDir and dataDir/backups exist, initializes monitor.db with WAL
// and connection PRAGMAs, runs pending SQL migrations, and opens the read pool.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("dataDir must not be empty")
	}
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data dir: %w", err)
	}
	return OpenFile(ctx, filepath.Join(absDir, "monitor.db"))
}

// OpenFile ensures the parent directory and sibling backups/ directory exist for dbPath,
// initializes the SQLite database with WAL and PRAGMAs, runs pending migrations, and opens
// both the single-writer and concurrent-reader pools.
func OpenFile(ctx context.Context, dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("dbPath must not be empty")
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	parentDir := filepath.Dir(absPath)
	backupsDir := filepath.Join(parentDir, "backups")
	if err := os.MkdirAll(backupsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data/backups directory: %w", err)
	}

	writer, err := sql.Open("sqlite", buildDSN(absPath, false))
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	if err := applyMigrations(ctx, writer); err != nil {
		_ = writer.Close()
		return nil, err
	}

	reader, err := sql.Open("sqlite", buildDSN(absPath, true))
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("open sqlite reader: %w", err)
	}
	readConns := max(4, runtime.NumCPU())
	reader.SetMaxOpenConns(readConns)
	reader.SetMaxIdleConns(readConns)

	store := &Store{
		Writer:     writer,
		Reader:     reader,
		DBPath:     absPath,
		BackupsDir: backupsDir,
	}
	if err := store.HealthCheck(ctx); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("initial sqlite health check: %w", err)
	}
	return store, nil
}

// HealthCheck probes both writer and reader SQLite pools with SELECT 1.
func (s *Store) HealthCheck(ctx context.Context) error {
	if s == nil || s.Writer == nil || s.Reader == nil {
		return errors.New("store is not initialized")
	}
	var one int
	if err := s.Writer.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("writer probe failed: %w", err)
	}
	if err := s.Reader.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("reader probe failed: %w", err)
	}
	return nil
}

// Close closes both reader and writer SQLite connection pools.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var errs []error
	if s.Reader != nil {
		if err := s.Reader.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.Writer != nil {
		if err := s.Writer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func buildDSN(dbPath string, readOnly bool) string {
	q := url.Values{}
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Set("_txlock", "immediate")
		q.Add("_pragma", "journal_mode(WAL)")
	}
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "temp_store(MEMORY)")

	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: q.Encode(),
	}
	return u.String()
}

type migrationFile struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migrationFile, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	migrations := make([]migrationFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			return nil, fmt.Errorf("invalid migration filename %q: expected NNN_name.sql", entry.Name())
		}
		ver, err := strconv.Atoi(prefix)
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("invalid migration version in %q: %w", entry.Name(), err)
		}
		content, err := fs.ReadFile(migrationsFS, "migrations/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, migrationFile{
			version: ver,
			name:    entry.Name(),
			sql:     string(content),
		})
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})
	return migrations, nil
}

func applyMigrations(ctx context.Context, writer *sql.DB) error {
	if _, err := writer.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version     INTEGER PRIMARY KEY,
    applied_at  INTEGER NOT NULL
);`); err != nil {
		return fmt.Errorf("ensure schema_migrations table: %w", err)
	}

	migrations, err := loadMigrations()
	if err != nil {
		return err
	}

	for _, m := range migrations {
		var existing int
		err := writer.QueryRowContext(ctx, "SELECT version FROM schema_migrations WHERE version = ?", m.version).Scan(&existing)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("query migration version %d: %w", m.version, err)
		}

		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("execute migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", m.version, time.Now().UTC().Unix()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", m.name, err)
		}
	}
	return nil
}
