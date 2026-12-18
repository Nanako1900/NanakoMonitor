package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	defaultDeleteBatchSize         = 10000
	defaultBackupKeepCount         = 7
	defaultInitialCleanupDelay     = 1 * time.Minute
	defaultCleanupInterval         = 1 * time.Hour
	defaultStartupBackupCheckDelay = 5 * time.Minute
	defaultRecalcDebounce          = 50 * time.Millisecond
)

// Config configures the historical time-series storage, rollup, retention, and daily backup service.
type Config struct {
	Now                     func() time.Time
	DeleteBatchSize         int
	BackupKeepCount         int
	InitialCleanupDelay     time.Duration
	CleanupInterval         time.Duration
	StartupBackupCheckDelay time.Duration
	RecalcDebounce          time.Duration
}

type bucketRange struct {
	minBucket int64
	maxBucket int64
}

// Service manages metrics_batch and ping_batch persistence, 5m/1h rollups, retention cleanup,
// history HTTP queries, and daily SQLite snapshots.
//
// CONCURRENCY INVARIANT: Service never acquires or interacts with machines.Service.keyMu.
// Ingestion transactions on store.Writer are short primary-key inserts, and backfill
// rollup recalculation runs asynchronously outside the ingestion path.
type Service struct {
	store  *db.Store
	logger *slog.Logger
	cfg    Config

	watermark5m atomic.Int64
	watermark1h atomic.Int64

	rollupMu sync.Mutex
	backupMu sync.Mutex

	dirtyMu       sync.Mutex
	dirty5m       map[string]bucketRange
	dirty1h       map[string]bucketRange
	dirtyNotifyCh chan struct{}
	recalcExecMu  sync.Mutex

	lifecycleMu sync.Mutex
	started     bool
	closed      bool
	stopCh      chan struct{}
	wg          sync.WaitGroup

	faultMu         sync.RWMutex
	testFaultIngest func(machineID string, batch protocol.MetricsBatchPayload) error
}

// NewService creates a new historical data & backup Service.
func NewService(cfg Config, store *db.Store, logger *slog.Logger) (*Service, error) {
	if store == nil || store.Writer == nil || store.Reader == nil {
		return nil, errors.New("history: database store must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.DeleteBatchSize <= 0 {
		cfg.DeleteBatchSize = defaultDeleteBatchSize
	}
	if cfg.BackupKeepCount <= 0 {
		cfg.BackupKeepCount = defaultBackupKeepCount
	}
	if cfg.InitialCleanupDelay <= 0 {
		cfg.InitialCleanupDelay = defaultInitialCleanupDelay
	}
	if cfg.CleanupInterval <= 0 {
		cfg.CleanupInterval = defaultCleanupInterval
	}
	if cfg.StartupBackupCheckDelay <= 0 {
		cfg.StartupBackupCheckDelay = defaultStartupBackupCheckDelay
	}
	if cfg.RecalcDebounce <= 0 {
		cfg.RecalcDebounce = defaultRecalcDebounce
	}

	svc := &Service{
		store:         store,
		logger:        logger,
		cfg:           cfg,
		dirty5m:       make(map[string]bucketRange),
		dirty1h:       make(map[string]bucketRange),
		dirtyNotifyCh: make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
	}
	svc.watermark5m.Store(-1)
	svc.watermark1h.Store(-1)
	return svc, nil
}

// SetTestFaultInjectIngest registers a test-only fault injector invoked before writing metrics_batch to SQLite.
func (s *Service) SetTestFaultInjectIngest(fn func(machineID string, batch protocol.MetricsBatchPayload) error) {
	s.faultMu.Lock()
	s.testFaultIngest = fn
	s.faultMu.Unlock()
}

func (s *Service) getTestFaultInjectIngest() func(string, protocol.MetricsBatchPayload) error {
	s.faultMu.RLock()
	defer s.faultMu.RUnlock()
	return s.testFaultIngest
}

// Start runs synchronous startup 5m/1h rollup catch-up so charts have zero gaps from prior runs,
// and launches the background schedulers for backfill recalculation, periodic rollups,
// retention cleanup, and daily SQLite snapshots.
func (s *Service) Start(ctx context.Context) error {
	s.lifecycleMu.Lock()
	if s.closed {
		s.lifecycleMu.Unlock()
		return errors.New("history: service is closed")
	}
	if s.started {
		s.lifecycleMu.Unlock()
		return nil
	}

	if err := s.CatchUpRollup(ctx, s.cfg.Now().UTC()); err != nil {
		s.lifecycleMu.Unlock()
		return fmt.Errorf("startup rollup catch-up: %w", err)
	}

	s.started = true
	s.wg.Add(4)
	go func() {
		defer s.wg.Done()
		s.recalcLoop(ctx)
	}()
	go func() {
		defer s.wg.Done()
		s.rollupSchedulerLoop(ctx)
	}()
	go func() {
		defer s.wg.Done()
		s.cleanupSchedulerLoop(ctx)
	}()
	go func() {
		defer s.wg.Done()
		s.backupSchedulerLoop(ctx)
	}()
	s.lifecycleMu.Unlock()
	return nil
}

// Close stops all background schedulers and waits for in-flight background tasks to exit.
func (s *Service) Close() {
	s.lifecycleMu.Lock()
	if !s.closed {
		s.closed = true
		close(s.stopCh)
	}
	s.lifecycleMu.Unlock()
	s.wg.Wait()
}

func (s *Service) isStarted() bool {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.started && !s.closed
}

func (s *Service) recalcLoop(parentCtx context.Context) {
	for {
		select {
		case <-parentCtx.Done():
			return
		case <-s.stopCh:
			return
		case <-s.dirtyNotifyCh:
			timer := time.NewTimer(s.cfg.RecalcDebounce)
			select {
			case <-parentCtx.Done():
				timer.Stop()
				return
			case <-s.stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
			if err := s.FlushBackfillRollups(parentCtx); err != nil && parentCtx.Err() == nil {
				s.logger.ErrorContext(parentCtx, "backfill rollup recalculation failed", slog.Any("error", err))
			}
		}
	}
}

// nextOffsetTick computes the duration from now until the next UTC timestamp satisfying ts % stepSec == offsetSec.
func nextOffsetTick(now time.Time, stepSec, offsetSec int64) time.Duration {
	nowUTC := now.UTC()
	nowUnix := nowUTC.Unix()
	k := (nowUnix - offsetSec) / stepSec
	nextUnix := k*stepSec + offsetSec
	for nextUnix <= nowUnix {
		nextUnix += stepSec
	}
	wait := time.Unix(nextUnix, 0).UTC().Sub(nowUTC)
	if wait < 10*time.Millisecond {
		wait = 10 * time.Millisecond
	}
	return wait
}

func (s *Service) rollupSchedulerLoop(parentCtx context.Context) {
	// Per docs/contracts/data-model.md §3.2 item 4:
	// - Every 5 minutes (+15s offset): advance 5m rollup to latest closed 5m bucket.
	// - Every hour (+30s offset): advance 1h rollup to latest closed 1h bucket.
	for {
		now := s.cfg.Now().UTC()
		wait5m := nextOffsetTick(now, Step5m, 15)
		wait1h := nextOffsetTick(now, Step1h, 30)
		wait := min(wait5m, wait1h)

		timer := time.NewTimer(wait)
		select {
		case <-parentCtx.Done():
			timer.Stop()
			return
		case <-s.stopCh:
			timer.Stop()
			return
		case <-timer.C:
			if err := s.CatchUpRollup(parentCtx, s.cfg.Now().UTC()); err != nil && parentCtx.Err() == nil {
				s.logger.ErrorContext(parentCtx, "scheduled rollup failed", slog.Any("error", err))
			}
		}
	}
}

func (s *Service) cleanupSchedulerLoop(parentCtx context.Context) {
	// Per docs/contracts/data-model.md §3.3:
	// First cleanup 1 minute after panel startup, then every 1 hour.
	initTimer := time.NewTimer(s.cfg.InitialCleanupDelay)
	select {
	case <-parentCtx.Done():
		initTimer.Stop()
		return
	case <-s.stopCh:
		initTimer.Stop()
		return
	case <-initTimer.C:
	}

	s.runScheduledCleanup(parentCtx)

	ticker := time.NewTicker(s.cfg.CleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-parentCtx.Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.runScheduledCleanup(parentCtx)
		}
	}
}

func (s *Service) runScheduledCleanup(ctx context.Context) {
	stats, err := s.RunRetentionCleanup(ctx, s.cfg.Now().UTC())
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "scheduled retention cleanup failed", slog.Any("error", err))
		}
		return
	}
	if stats.TotalDeleted() > 0 {
		s.logger.InfoContext(ctx, "completed retention cleanup",
			slog.Int64("metrics_30s", stats.Metrics30s),
			slog.Int64("metrics_5m", stats.Metrics5m),
			slog.Int64("metrics_1h", stats.Metrics1h),
			slog.Int64("ping_1m", stats.Ping1m),
			slog.Int64("ping_5m", stats.Ping5m),
			slog.Int64("ping_1h", stats.Ping1h),
			slog.Int64("sessions", stats.Sessions),
		)
	}
}

func (s *Service) backupSchedulerLoop(parentCtx context.Context) {
	// Per docs/contracts/data-model.md §5.1:
	// 1. 5 minutes after startup, run a catch-up backup if the latest backup is >24h old (or absent).
	// 2. Every day at UTC 03:00, generate a daily snapshot and keep the newest 7.
	startupCheckTimer := time.NewTimer(s.cfg.StartupBackupCheckDelay)
	startupCheckCh := startupCheckTimer.C
	defer func() {
		if startupCheckTimer != nil {
			startupCheckTimer.Stop()
		}
	}()

	for {
		now := s.cfg.Now().UTC()
		dailyTimer := time.NewTimer(nextUTC0300(now))

		select {
		case <-parentCtx.Done():
			dailyTimer.Stop()
			return
		case <-s.stopCh:
			dailyTimer.Stop()
			return
		case <-startupCheckCh:
			dailyTimer.Stop()
			startupCheckCh = nil
			nowCheck := s.cfg.Now().UTC()
			needed, err := s.NeedsStartupBackup(nowCheck)
			if err != nil {
				s.logger.ErrorContext(parentCtx, "check startup backup age failed", slog.Any("error", err))
				continue
			}
			if needed {
				path, bErr := s.RunBackup(parentCtx, nowCheck)
				if bErr != nil && parentCtx.Err() == nil {
					s.logger.ErrorContext(parentCtx, "startup catch-up backup failed", slog.Any("error", bErr))
				} else if bErr == nil {
					s.logger.InfoContext(parentCtx, "created startup catch-up sqlite backup", slog.String("path", path))
				}
			}
		case <-dailyTimer.C:
			nowDaily := s.cfg.Now().UTC()
			path, err := s.RunBackup(parentCtx, nowDaily)
			if err != nil && parentCtx.Err() == nil {
				s.logger.ErrorContext(parentCtx, "daily sqlite backup failed", slog.Any("error", err))
			} else if err == nil {
				s.logger.InfoContext(parentCtx, "created daily sqlite backup", slog.String("path", path))
			}
		}
	}
}
