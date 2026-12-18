package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const (
	defaultAgentPingInterval   = 10 * time.Second
	defaultAgentReadTimeout    = 15 * time.Second
	defaultOfflineGracePeriod  = 30 * time.Second
	defaultBrowserPingInterval = 20 * time.Second
	defaultBrowserReadTimeout  = 45 * time.Second
	defaultWSWriteTimeout      = 10 * time.Second
	defaultDeleteBatchSize     = 10000
	deleteCleanupTimeout       = 2 * time.Minute
)

// Config configures the machine management, agent WebSocket, and browser WebSocket service.
type Config struct {
	PublicURL           string
	PanelVersion        string
	AgentReleaseVersion string
	TrustedProxies      []netip.Prefix
	SessionValidator    func(ctx context.Context, tokenHash string) bool
	Now                 func() time.Time

	AgentPingInterval   time.Duration
	AgentReadTimeout    time.Duration
	OfflineGracePeriod  time.Duration
	BrowserPingInterval time.Duration
	BrowserReadTimeout  time.Duration
	WriteTimeout        time.Duration
	DeleteBatchSize     int

	// History persistence hooks. When nil, batches are acked with accepted_count = 0 and dropped.
	OnMetricsBatch func(ctx context.Context, machineID string, batch protocol.MetricsBatchPayload) (int, error)
	OnPingBatch    func(ctx context.Context, machineID string, batch protocol.PingBatchPayload) (int, error)
}

// machineRuntime holds the live in-memory state of one machine (realtime metrics,
// online flag, active Agent WebSocket connection, 30s offline timer, and active key_hash).
type machineRuntime struct {
	currentKeyHash  string
	isPublic        bool
	deleting        bool
	online          bool
	lastSeenAt      int64
	latestMetrics   *protocol.RealtimeMetrics
	activeConn      *agentConn
	offlineTimer    *time.Timer
	offlineTimerGen uint64
}

// Service manages machine lifecycle CRUD, Agent WebSocket connections, in-memory realtime state,
// and public/admin browser WebSocket push streams.
type Service struct {
	store        *db.Store
	logger       *slog.Logger
	cfg          Config
	publicURL    string
	publicOrigin string

	// keyMu serializes key creation, key rotation, machine deletion tombstoning,
	// and Agent WebSocket registration/hello verification so an old-key handshake
	// racing with regenerate-key can never register or push online=true (NNK-20).
	keyMu sync.Mutex

	mu      sync.RWMutex
	runtime map[string]*machineRuntime
	closed  bool

	targetsRevision atomic.Int64

	browserMu      sync.RWMutex
	publicSubs     map[*browserClient]struct{}
	adminSubs      map[*browserClient]struct{}
	adminBySession map[string]map[*browserClient]struct{}

	// Test-only hooks (nil in production) for deterministic race/interleaving regression tests.
	testHookAfterAgentKeyLookup   func(machineID string)
	testHookBeforeBroadcast       func(eventType string, machineID string)
	testHookAfterBrowserWSUpgrade func(isAdmin bool)
	testHookBeforeDeletePurge     func(machineID string)
}

// NewService constructs and initializes a machine management & live WebSocket Service.
func NewService(cfg Config, store *db.Store, logger *slog.Logger) (*Service, error) {
	if store == nil || store.Writer == nil || store.Reader == nil {
		return nil, errors.New("machines: database store must not be nil")
	}
	publicURL := strings.TrimSuffix(strings.TrimSpace(cfg.PublicURL), "/")
	if publicURL == "" {
		return nil, errors.New("machines: PublicURL is required")
	}
	publicOrigin, err := auth.ParseCanonicalOrigin(publicURL, true)
	if err != nil {
		return nil, fmt.Errorf("machines: invalid PublicURL %q: %w", cfg.PublicURL, err)
	}
	if logger == nil {
		logger = slog.Default()
	}

	if strings.TrimSpace(cfg.PanelVersion) == "" {
		cfg.PanelVersion = version.Version
	}
	if strings.TrimSpace(cfg.AgentReleaseVersion) == "" {
		cfg.AgentReleaseVersion = cfg.PanelVersion
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.AgentPingInterval <= 0 {
		cfg.AgentPingInterval = defaultAgentPingInterval
	}
	if cfg.AgentReadTimeout <= 0 {
		cfg.AgentReadTimeout = defaultAgentReadTimeout
	}
	if cfg.OfflineGracePeriod <= 0 {
		cfg.OfflineGracePeriod = defaultOfflineGracePeriod
	}
	if cfg.BrowserPingInterval <= 0 {
		cfg.BrowserPingInterval = defaultBrowserPingInterval
	}
	if cfg.BrowserReadTimeout <= 0 {
		cfg.BrowserReadTimeout = defaultBrowserReadTimeout
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = defaultWSWriteTimeout
	}
	if cfg.DeleteBatchSize <= 0 {
		cfg.DeleteBatchSize = defaultDeleteBatchSize
	}

	svc := &Service{
		store:          store,
		logger:         logger,
		cfg:            cfg,
		publicURL:      publicURL,
		publicOrigin:   publicOrigin,
		runtime:        make(map[string]*machineRuntime),
		publicSubs:     make(map[*browserClient]struct{}),
		adminSubs:      make(map[*browserClient]struct{}),
		adminBySession: make(map[string]map[*browserClient]struct{}),
	}
	svc.targetsRevision.Store(1)

	// Hydrate active key hashes and visibility flags for existing non-deleting machines.
	rows, err := svc.queryMachinesFromDB(context.Background(), false)
	if err != nil {
		return nil, fmt.Errorf("machines: load initial state: %w", err)
	}
	for _, r := range rows {
		rt := &machineRuntime{
			currentKeyHash: r.KeyHash,
			isPublic:       r.IsPublic,
		}
		if r.LastSeenAt != nil {
			rt.lastSeenAt = *r.LastSeenAt
		}
		svc.runtime[r.ID] = rt
	}

	return svc, nil
}

// ResumePendingDeletions finishes deleting any machine or Ping target left in deleting = 1 by a prior
// crash/restart (data-model.md §3.3).
func (s *Service) ResumePendingDeletions(ctx context.Context) error {
	for _, job := range []struct {
		kind  string
		query string
		purge func(context.Context, string) error
	}{
		{"machine", "SELECT id FROM machines WHERE deleting = 1", s.purgeTombstonedMachineData},
		{"ping target", "SELECT id FROM ping_targets WHERE deleting = 1", s.purgeTombstonedTarget},
	} {
		ids, err := s.queryIDs(ctx, job.query)
		if err != nil {
			return fmt.Errorf("scan pending %s deletions: %w", job.kind, err)
		}
		for _, id := range ids {
			if err := job.purge(ctx, id); err != nil {
				return err
			}
			s.logger.InfoContext(ctx, "completed resumed cleanup", slog.String("kind", job.kind), slog.String("id", id))
		}
	}
	return nil
}

func (s *Service) queryIDs(ctx context.Context, query string) ([]string, error) {
	rows, err := s.store.Reader.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Close shuts down active offline timers and active agent/browser WebSocket connections.
func (s *Service) Close() {
	s.keyMu.Lock()
	s.mu.Lock()
	s.closed = true
	var agentConns []*agentConn
	for _, rt := range s.runtime {
		if rt.offlineTimer != nil {
			rt.offlineTimer.Stop()
			rt.offlineTimer = nil
		}
		rt.offlineTimerGen++
		if rt.activeConn != nil {
			agentConns = append(agentConns, rt.activeConn)
			rt.activeConn = nil
		}
	}
	s.mu.Unlock()
	s.keyMu.Unlock()

	for _, ac := range agentConns {
		ac.closeWithCode(1001, "going_away")
	}
	s.closeAllBrowserClients()
}

// CreateMachineParams holds validated inputs for CreateMachine.
type CreateMachineParams struct {
	Name      string
	IsPublic  bool
	SortOrder *int
}

// CreateMachine creates a new machine, stores only SHA-256(agent_key), and returns the one-time
// plaintext key and install command (AC-10, AC-12).
func (s *Service) CreateMachine(ctx context.Context, params CreateMachineParams) (MachineKeyIssuedResponse, error) {
	name, err := ValidateMachineName(params.Name)
	if err != nil {
		return MachineKeyIssuedResponse{}, err
	}

	now := s.cfg.Now().UTC()
	nowUnix := now.Unix()
	id, err := GenerateUUIDv7(now)
	if err != nil {
		return MachineKeyIssuedResponse{}, err
	}
	rawKey, keyHash, err := GenerateAgentKey()
	if err != nil {
		return MachineKeyIssuedResponse{}, err
	}

	s.keyMu.Lock()
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("begin create machine tx: %w", err)
	}

	sortOrder := 0
	if params.SortOrder != nil {
		sortOrder = *params.SortOrder
	} else {
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(sort_order), 0) + 1 FROM machines WHERE deleting = 0").Scan(&sortOrder); err != nil {
			_ = tx.Rollback()
			s.keyMu.Unlock()
			return MachineKeyIssuedResponse{}, fmt.Errorf("compute next sort_order: %w", err)
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO machines (
			id, name, key_hash, is_public, deleting, sort_order,
			key_rotated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		id, name, keyHash, boolToInt(params.IsPublic), sortOrder, nowUnix, nowUnix, nowUnix,
	); err != nil {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("insert machine: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("commit create machine: %w", err)
	}

	s.mu.Lock()
	s.runtime[id] = &machineRuntime{
		currentKeyHash: keyHash,
		isPublic:       params.IsPublic,
		online:         false,
	}
	s.mu.Unlock()

	row := machineRow{
		ID:           id,
		Name:         name,
		KeyHash:      keyHash,
		IsPublic:     params.IsPublic,
		SortOrder:    sortOrder,
		KeyRotatedAt: nowUnix,
		CreatedAt:    nowUnix,
		UpdatedAt:    nowUnix,
	}
	view := s.toAdminMachine(row)
	s.notifyMachineUpserted(view)
	s.keyMu.Unlock()

	return MachineKeyIssuedResponse{
		Machine:        view,
		AgentKey:       rawKey,
		InstallCommand: BuildInstallCommand(s.publicURL, rawKey, s.cfg.AgentReleaseVersion),
	}, nil
}

// ListAdminMachines returns all non-deleting machines ordered by sort_order ASC, created_at ASC, id ASC (AC-21, AC-41).
func (s *Service) ListAdminMachines(ctx context.Context) (AdminMachineListResponse, error) {
	rows, err := s.queryMachinesFromDB(ctx, false)
	if err != nil {
		return AdminMachineListResponse{}, err
	}
	machines := make([]AdminMachine, 0, len(rows))
	for _, r := range rows {
		machines = append(machines, s.toAdminMachine(r))
	}
	return AdminMachineListResponse{
		ServerTime:       formatRFC3339(s.cfg.Now().UTC().Unix()),
		PanelVersion:     s.cfg.PanelVersion,
		UninstallCommand: BuildUninstallCommand(s.cfg.AgentReleaseVersion),
		Machines:         machines,
	}, nil
}

// GetAdminMachine returns a single machine (including unpublic) and its effective Ping targets (AC-21, AC-41).
func (s *Service) GetAdminMachine(ctx context.Context, machineID string) (AdminMachineDetailResponse, error) {
	row, err := s.queryMachineByIDFromDB(ctx, s.store.Reader, machineID, false)
	if err != nil {
		return AdminMachineDetailResponse{}, err
	}
	targets, err := queryAdminPingTargets(ctx, s.store.Reader, effectiveTargetWhere, machineID)
	if err != nil {
		return AdminMachineDetailResponse{}, err
	}
	return AdminMachineDetailResponse{
		ServerTime:  formatRFC3339(s.cfg.Now().UTC().Unix()),
		Machine:     s.toAdminMachine(row),
		PingTargets: targets,
	}, nil
}

// ListPublicMachines returns all is_public = true machines ordered by sort_order ASC, created_at ASC, id ASC (AC-20, AC-39, AC-40, AC-41, AC-43).
func (s *Service) ListPublicMachines(ctx context.Context) (PublicMachineListResponse, error) {
	rows, err := s.queryMachinesFromDB(ctx, true)
	if err != nil {
		return PublicMachineListResponse{}, err
	}
	machines := make([]PublicMachineSummary, 0, len(rows))
	for _, r := range rows {
		machines = append(machines, s.toAdminMachine(r).ToPublicSummary())
	}
	return PublicMachineListResponse{
		ServerTime: formatRFC3339(s.cfg.Now().UTC().Unix()),
		Machines:   machines,
	}, nil
}

// GetPublicMachine returns a single is_public = true machine and its effective public Ping target metadata (AC-37, AC-39, AC-40, AC-41).
func (s *Service) GetPublicMachine(ctx context.Context, machineID string) (PublicMachineDetailResponse, error) {
	row, err := s.queryMachineByIDFromDB(ctx, s.store.Reader, machineID, true)
	if err != nil {
		return PublicMachineDetailResponse{}, err
	}
	targets, err := QueryEffectivePublicPingTargets(ctx, s.store.Reader, machineID)
	if err != nil {
		return PublicMachineDetailResponse{}, err
	}
	return PublicMachineDetailResponse{
		ServerTime:  formatRFC3339(s.cfg.Now().UTC().Unix()),
		Machine:     s.toAdminMachine(row).ToPublicSummary(),
		PingTargets: targets,
	}, nil
}

// UpdateMachineParams specifies partial updates for PATCH /api/v1/admin/machines/{machine_id}.
type UpdateMachineParams struct {
	Name      *string
	IsPublic  *bool
	SortOrder *int
}

// UpdateMachine partially updates name, is_public, and/or sort_order, broadcasting machine_upserted
// (and machine_removed to public WS when is_public transitions from true -> false) (AC-20, AC-41).
func (s *Service) UpdateMachine(ctx context.Context, machineID string, params UpdateMachineParams) (AdminMachine, error) {
	if params.Name == nil && params.IsPublic == nil && params.SortOrder == nil {
		return AdminMachine{}, &ValidationError{
			Message: "至少需要提供一个要修改的字段",
		}
	}

	var validatedName string
	if params.Name != nil {
		var err error
		validatedName, err = ValidateMachineName(*params.Name)
		if err != nil {
			return AdminMachine{}, err
		}
	}

	nowUnix := s.cfg.Now().UTC().Unix()

	s.keyMu.Lock()
	defer s.keyMu.Unlock()

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return AdminMachine{}, fmt.Errorf("begin update machine tx: %w", err)
	}

	existing, err := scanMachineRow(tx.QueryRowContext(
		ctx,
		"SELECT "+selectMachineColumns+" FROM machines WHERE id = ? AND deleting = 0",
		machineID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		return AdminMachine{}, ErrMachineNotFound
	}
	if err != nil {
		_ = tx.Rollback()
		return AdminMachine{}, fmt.Errorf("load machine for update: %w", err)
	}

	wasPublic := existing.IsPublic
	if params.Name != nil {
		existing.Name = validatedName
	}
	if params.IsPublic != nil {
		existing.IsPublic = *params.IsPublic
	}
	if params.SortOrder != nil {
		existing.SortOrder = *params.SortOrder
	}
	existing.UpdatedAt = nowUnix

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE machines
		 SET name = ?, is_public = ?, sort_order = ?, updated_at = ?
		 WHERE id = ? AND deleting = 0`,
		existing.Name, boolToInt(existing.IsPublic), existing.SortOrder, existing.UpdatedAt, machineID,
	); err != nil {
		_ = tx.Rollback()
		return AdminMachine{}, fmt.Errorf("update machine %s: %w", machineID, err)
	}

	if err := tx.Commit(); err != nil {
		return AdminMachine{}, fmt.Errorf("commit update machine %s: %w", machineID, err)
	}

	s.mu.Lock()
	rt := s.ensureRuntimeLocked(existing)
	rt.isPublic = existing.IsPublic
	s.mu.Unlock()

	view := s.toAdminMachine(existing)
	if hook := s.getTestHookBeforeBroadcast(); hook != nil {
		hook("update_machine", machineID)
	}
	if wasPublic && !existing.IsPublic {
		// Machine became private: admin WS receives machine_upserted (is_public: false);
		// public WS immediately receives machine_removed (openapi.yaml & browser-ws-protocol.md §2.4).
		s.notifyAdminMachineUpserted(view)
		s.notifyPublicMachineRemoved(machineID)
	} else {
		s.notifyMachineUpserted(view)
	}

	return view, nil
}

// ReorderMachines assigns deterministic sort_order 1..N in a single transaction and broadcasts
// machine_upserted in the new order for machines whose sort_order changed (AC-20).
func (s *Service) ReorderMachines(ctx context.Context, machineIDs []string) (AdminMachineListResponse, error) {
	if machineIDs == nil {
		return AdminMachineListResponse{}, &ValidationError{
			Field:   "machine_ids",
			Message: "machine_ids 必须不重复地包含当前全部机器 ID",
		}
	}

	seen := make(map[string]struct{}, len(machineIDs))
	for _, id := range machineIDs {
		if id == "" {
			return AdminMachineListResponse{}, &ValidationError{
				Field:   "machine_ids",
				Message: "machine_ids 不能包含空 ID",
			}
		}
		if _, dup := seen[id]; dup {
			return AdminMachineListResponse{}, &ValidationError{
				Field:   "machine_ids",
				Message: "machine_ids 必须不重复地包含当前全部机器 ID",
			}
		}
		seen[id] = struct{}{}
	}

	nowUnix := s.cfg.Now().UTC().Unix()

	s.keyMu.Lock()
	defer s.keyMu.Unlock()

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return AdminMachineListResponse{}, fmt.Errorf("begin reorder machines tx: %w", err)
	}

	rows, err := tx.QueryContext(ctx, "SELECT id, sort_order FROM machines WHERE deleting = 0")
	if err != nil {
		_ = tx.Rollback()
		return AdminMachineListResponse{}, fmt.Errorf("query existing machines for reorder: %w", err)
	}
	existingOrder := make(map[string]int)
	for rows.Next() {
		var id string
		var ord int
		if scanErr := rows.Scan(&id, &ord); scanErr != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return AdminMachineListResponse{}, fmt.Errorf("scan machine order: %w", scanErr)
		}
		existingOrder[id] = ord
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = tx.Rollback()
		return AdminMachineListResponse{}, err
	}
	_ = rows.Close()

	if len(machineIDs) != len(existingOrder) {
		_ = tx.Rollback()
		return AdminMachineListResponse{}, &ValidationError{
			Field:   "machine_ids",
			Message: "machine_ids 必须不重复地包含当前全部机器 ID",
		}
	}
	for _, id := range machineIDs {
		if _, exists := existingOrder[id]; !exists {
			_ = tx.Rollback()
			return AdminMachineListResponse{}, &ValidationError{
				Field:   "machine_ids",
				Message: "machine_ids 必须不重复地包含当前全部机器 ID",
			}
		}
	}

	changedIDs := make([]string, 0, len(machineIDs))
	for idx, id := range machineIDs {
		newOrder := idx + 1
		if existingOrder[id] == newOrder {
			continue
		}
		if _, err := tx.ExecContext(
			ctx,
			"UPDATE machines SET sort_order = ?, updated_at = ? WHERE id = ? AND deleting = 0",
			newOrder, nowUnix, id,
		); err != nil {
			_ = tx.Rollback()
			return AdminMachineListResponse{}, fmt.Errorf("update sort_order for %s: %w", id, err)
		}
		changedIDs = append(changedIDs, id)
	}

	if err := tx.Commit(); err != nil {
		return AdminMachineListResponse{}, fmt.Errorf("commit reorder machines: %w", err)
	}

	resp, err := s.ListAdminMachines(ctx)
	if err != nil {
		return AdminMachineListResponse{}, err
	}

	if len(changedIDs) > 0 {
		byID := make(map[string]AdminMachine, len(resp.Machines))
		for _, m := range resp.Machines {
			byID[m.ID] = m
		}
		for _, id := range changedIDs {
			if m, ok := byID[id]; ok {
				s.notifyMachineUpserted(m)
			}
		}
	}

	return resp, nil
}

// RegenerateKey rotates key_hash & key_rotated_at for machineID, immediately disconnects any
// active Agent connection with Close 4001, cancels any pending 30s offline timer, immediately
// sets online = false & latest_metrics = null, broadcasts online = false machine_upserted,
// and returns the one-time new key + install command (AC-12, AC-13, AC-15, NNK-20).
func (s *Service) RegenerateKey(ctx context.Context, machineID string) (MachineKeyIssuedResponse, error) {
	rawKey, newKeyHash, err := GenerateAgentKey()
	if err != nil {
		return MachineKeyIssuedResponse{}, err
	}
	nowUnix := s.cfg.Now().UTC().Unix()

	// Serialize key rotation with Agent WebSocket connection registration and hello handling (NNK-20).
	s.keyMu.Lock()
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("begin regenerate key tx: %w", err)
	}

	row, err := scanMachineRow(tx.QueryRowContext(
		ctx,
		"SELECT "+selectMachineColumns+" FROM machines WHERE id = ? AND deleting = 0",
		machineID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, ErrMachineNotFound
	}
	if err != nil {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("load machine for key rotation: %w", err)
	}

	// Preserve any newer in-memory last_seen_at in SQLite before resetting runtime state.
	s.mu.RLock()
	var memLastSeen int64
	if rt, ok := s.runtime[machineID]; ok {
		memLastSeen = rt.lastSeenAt
	}
	s.mu.RUnlock()
	if memLastSeen > 0 && (row.LastSeenAt == nil || memLastSeen > *row.LastSeenAt) {
		v := memLastSeen
		row.LastSeenAt = &v
	}

	row.KeyHash = newKeyHash
	row.KeyRotatedAt = nowUnix
	row.UpdatedAt = nowUnix

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE machines
		 SET key_hash = ?, key_rotated_at = ?, last_seen_at = ?, updated_at = ?
		 WHERE id = ? AND deleting = 0`,
		newKeyHash, nowUnix, row.LastSeenAt, nowUnix, machineID,
	); err != nil {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("update rotated key_hash: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.keyMu.Unlock()
		return MachineKeyIssuedResponse{}, fmt.Errorf("commit key rotation: %w", err)
	}

	var oldConn *agentConn
	s.mu.Lock()
	rt := s.ensureRuntimeLocked(row)
	rt.currentKeyHash = newKeyHash
	if rt.offlineTimer != nil {
		rt.offlineTimer.Stop()
		rt.offlineTimer = nil
	}
	rt.offlineTimerGen++
	oldConn = rt.activeConn
	rt.activeConn = nil
	rt.online = false
	rt.latestMetrics = nil
	s.mu.Unlock()

	// Enqueue machine_upserted(online=false) inside keyMu so no prior online=true broadcast
	// can ever overtake key rotation; close the revoked Agent socket AFTER releasing keyMu
	// so no network write occurs while holding any lock.
	view := s.toAdminMachine(row)
	s.notifyMachineUpserted(view)
	s.keyMu.Unlock()

	if oldConn != nil {
		oldConn.closeWithCode(protocol.CloseKeyRevoked, protocol.ReasonKeyRevoked)
	}

	return MachineKeyIssuedResponse{
		Machine:        view,
		AgentKey:       rawKey,
		InstallCommand: BuildInstallCommand(s.publicURL, rawKey, s.cfg.AgentReleaseVersion),
	}, nil
}

// DeleteMachine executes the contract 3-step race-free deletion (data-model.md §3.3, AC-14, AC-15):
//  1. Single transaction setting deleting = 1 and overwriting key_hash with an unissued random hash;
//  2. Immediate Close 4002 on active Agent WS and machine_removed broadcast to browser WS;
//  3. Primary-key-prefix batch cleanup of all 6 time-series tables followed by physical row deletion.
func (s *Service) DeleteMachine(ctx context.Context, machineID string) error {
	tombstoneHash, err := GenerateUnissuedKeyHash()
	if err != nil {
		return err
	}
	nowUnix := s.cfg.Now().UTC().Unix()

	s.keyMu.Lock()
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		s.keyMu.Unlock()
		return fmt.Errorf("begin delete machine tx: %w", err)
	}

	var isPublicInt int
	err = tx.QueryRowContext(
		ctx,
		"SELECT is_public FROM machines WHERE id = ? AND deleting = 0",
		machineID,
	).Scan(&isPublicInt)
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return ErrMachineNotFound
	}
	if err != nil {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return fmt.Errorf("load machine for delete: %w", err)
	}
	wasPublic := isPublicInt != 0

	res, err := tx.ExecContext(
		ctx,
		`UPDATE machines
		 SET deleting = 1, key_hash = ?, updated_at = ?
		 WHERE id = ? AND deleting = 0`,
		tombstoneHash, nowUnix, machineID,
	)
	if err != nil {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return fmt.Errorf("mark machine deleting: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		_ = tx.Rollback()
		s.keyMu.Unlock()
		return ErrMachineNotFound
	}
	if err := tx.Commit(); err != nil {
		s.keyMu.Unlock()
		return fmt.Errorf("commit machine tombstone: %w", err)
	}

	var oldConn *agentConn
	s.mu.Lock()
	if rt, ok := s.runtime[machineID]; ok {
		rt.deleting = true
		rt.currentKeyHash = tombstoneHash
		if rt.offlineTimer != nil {
			rt.offlineTimer.Stop()
			rt.offlineTimer = nil
		}
		rt.offlineTimerGen++
		oldConn = rt.activeConn
		rt.activeConn = nil
		rt.online = false
		rt.latestMetrics = nil
		delete(s.runtime, machineID)
	}
	s.mu.Unlock()

	// Step 2: Enqueue machine_removed inside keyMu (non-blocking channel send) to preserve
	// strict event ordering with snapshot/upsert/realtime; close active Agent WS with 4002
	// after releasing keyMu so no network I/O runs under locks.
	s.notifyMachineRemoved(machineID, wasPublic)
	s.keyMu.Unlock()

	if oldConn != nil {
		oldConn.closeWithCode(protocol.CloseMachineDeleted, protocol.ReasonMachineDeleted)
	}

	if hook := s.getTestHookBeforeDeletePurge(); hook != nil {
		hook(machineID)
	}

	// Step 3: Batch-delete all 6 WITHOUT ROWID time-series tables and physically remove machines row.
	// Use an independent context detached from HTTP client cancellation so a client disconnect
	// after Step 1 committed the tombstone cannot abort cleanup with a 500 error.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteCleanupTimeout)
	defer cancel()
	if err := s.purgeTombstonedMachineData(cleanupCtx, machineID); err != nil {
		return err
	}
	return nil
}

func (s *Service) ensureRuntimeLocked(row machineRow) *machineRuntime {
	rt, ok := s.runtime[row.ID]
	if !ok {
		rt = &machineRuntime{
			currentKeyHash: row.KeyHash,
			isPublic:       row.IsPublic,
		}
		if row.LastSeenAt != nil {
			rt.lastSeenAt = *row.LastSeenAt
		}
		s.runtime[row.ID] = rt
	}
	return rt
}

func (s *Service) toAdminMachine(row machineRow) AdminMachine {
	var online bool
	var latestMetrics *protocol.RealtimeMetrics
	var memLastSeen int64

	s.mu.RLock()
	if rt, ok := s.runtime[row.ID]; ok && !rt.deleting {
		online = rt.online
		memLastSeen = rt.lastSeenAt
		if online && rt.latestMetrics != nil {
			latestMetrics = cloneRealtimeMetricsPtr(rt.latestMetrics)
		}
	}
	s.mu.RUnlock()

	var effectiveLastSeen *int64
	if row.LastSeenAt != nil {
		v := *row.LastSeenAt
		effectiveLastSeen = &v
	}
	if memLastSeen > 0 && (effectiveLastSeen == nil || memLastSeen > *effectiveLastSeen) {
		v := memLastSeen
		effectiveLastSeen = &v
	}

	return AdminMachine{
		ID:             row.ID,
		Name:           row.Name,
		IsPublic:       row.IsPublic,
		SortOrder:      row.SortOrder,
		Online:         online,
		LastSeenAt:     formatOptionalRFC3339(effectiveLastSeen),
		AgentVersion:   cloneStringPtr(row.AgentVersion),
		IPv4:           cloneStringPtr(row.IPv4),
		IPv6:           cloneStringPtr(row.IPv6),
		SystemInfo:     row.systemInfo(),
		LatestMetrics:  latestMetrics,
		UpgradeCommand: BuildUpgradeCommand(s.cfg.AgentReleaseVersion),
		CreatedAt:      formatRFC3339(row.CreatedAt),
		UpdatedAt:      formatRFC3339(row.UpdatedAt),
	}
}
