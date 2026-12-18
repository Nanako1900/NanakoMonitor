package history

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	backupFilePrefix     = "monitor-"
	backupFileSuffix     = ".db"
	backupTimestampShape = "20060102-150405"
	startupBackupMaxAge  = 24 * time.Hour
)

// BackupEntry describes one completed daily SQLite snapshot file inside /data/backups.
type BackupEntry struct {
	Name      string
	Path      string
	Timestamp time.Time
}

// nextUTC0300 returns the duration until the next daily UTC 03:00:00 wall-clock boundary.
func nextUTC0300(now time.Time) time.Duration {
	u := now.UTC()
	target := time.Date(u.Year(), u.Month(), u.Day(), 3, 0, 0, 0, time.UTC)
	if !target.After(u) {
		target = target.AddDate(0, 0, 1)
	}
	wait := target.Sub(u)
	if wait < 10*time.Millisecond {
		wait = 10 * time.Millisecond
	}
	return wait
}

// RunBackup executes an online SQLite snapshot via VACUUM INTO '<path>.tmp', atomically renames
// it to monitor-YYYYMMDD-HHMMSS.db, and prunes older snapshots keeping the newest BackupKeepCount (7)
// (docs/contracts/data-model.md §5.1, ADR-0002 §5, AC-49).
//
// RunBackup uses a dedicated short-lived WAL reader connection so store.Writer (MaxOpenConns=1)
// remains completely unblocked for concurrent Agent ingestion and admin writes.
func (s *Service) RunBackup(ctx context.Context, now time.Time) (string, error) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()

	if err := os.MkdirAll(s.store.BackupsDir, 0o750); err != nil {
		return "", fmt.Errorf("ensure backups dir: %w", err)
	}

	// Clean up any leftover *.db.tmp artifacts from an interrupted previous run.
	if entries, err := os.ReadDir(s.store.BackupsDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), backupFilePrefix) && strings.HasSuffix(e.Name(), ".db.tmp") {
				_ = os.Remove(filepath.Join(s.store.BackupsDir, e.Name()))
			}
		}
	}

	stamp := now.UTC().Format(backupTimestampShape)
	fileName := backupFilePrefix + stamp + backupFileSuffix
	finalPath := filepath.Join(s.store.BackupsDir, fileName)
	tmpPath := finalPath + ".tmp"
	_ = os.Remove(tmpPath)

	backupConn, err := openBackupSourceConn(s.store.DBPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = backupConn.Close() }()

	escapedTmp := strings.ReplaceAll(filepath.ToSlash(tmpPath), "'", "''")
	vacuumSQL := fmt.Sprintf("VACUUM INTO '%s'", escapedTmp)
	if _, err := backupConn.ExecContext(ctx, vacuumSQL); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("sqlite vacuum into %s: %w", tmpPath, err)
	}
	_ = backupConn.Close()

	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("chmod backup %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("atomic rename backup %s -> %s: %w", tmpPath, finalPath, err)
	}

	keepCount := s.cfg.BackupKeepCount
	if keepCount <= 0 {
		keepCount = defaultBackupKeepCount
	}
	if err := pruneOldBackups(s.store.BackupsDir, keepCount); err != nil {
		return finalPath, err
	}

	return finalPath, nil
}

// ListBackups returns all valid monitor-YYYYMMDD-HHMMSS.db snapshots in BackupsDir sorted newest-first.
func (s *Service) ListBackups() ([]BackupEntry, error) {
	return listValidBackups(s.store.BackupsDir)
}

// NeedsStartupBackup reports whether no valid backup exists within the preceding 24 hours at now
// (docs/contracts/data-model.md §5.1).
func (s *Service) NeedsStartupBackup(now time.Time) (bool, error) {
	backups, err := listValidBackups(s.store.BackupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	if len(backups) == 0 {
		return true, nil
	}
	age := now.UTC().Sub(backups[0].Timestamp)
	return age > startupBackupMaxAge, nil
}

func openBackupSourceConn(dbPath string) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: q.Encode(),
	}
	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open sqlite backup connection: %w", err)
	}
	conn.SetMaxOpenConns(1)
	return conn, nil
}

func listValidBackups(backupsDir string) ([]BackupEntry, error) {
	dirEntries, err := os.ReadDir(backupsDir)
	if err != nil {
		return nil, err
	}
	var out []BackupEntry
	for _, e := range dirEntries {
		if e.IsDir() {
			continue
		}
		ts, ok := parseBackupFilename(e.Name())
		if !ok {
			continue
		}
		out = append(out, BackupEntry{
			Name:      e.Name(),
			Path:      filepath.Join(backupsDir, e.Name()),
			Timestamp: ts,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Timestamp.Equal(out[j].Timestamp) {
			return out[i].Name > out[j].Name
		}
		return out[i].Timestamp.After(out[j].Timestamp)
	})
	return out, nil
}

func parseBackupFilename(name string) (time.Time, bool) {
	if !strings.HasPrefix(name, backupFilePrefix) || !strings.HasSuffix(name, backupFileSuffix) {
		return time.Time{}, false
	}
	rawStamp := strings.TrimSuffix(strings.TrimPrefix(name, backupFilePrefix), backupFileSuffix)
	if len(rawStamp) != len(backupTimestampShape) {
		return time.Time{}, false
	}
	ts, err := time.ParseInLocation(backupTimestampShape, rawStamp, time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

func pruneOldBackups(backupsDir string, keepCount int) error {
	backups, err := listValidBackups(backupsDir)
	if err != nil {
		return fmt.Errorf("list backups for pruning: %w", err)
	}
	if len(backups) <= keepCount {
		return nil
	}
	var firstErr error
	for _, old := range backups[keepCount:] {
		if err := os.Remove(old.Path); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = fmt.Errorf("remove old backup %s: %w", old.Path, err)
		}
	}
	return firstErr
}
