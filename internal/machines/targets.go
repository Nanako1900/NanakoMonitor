package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	// MetaKeyPresetsSeeded marks in system_meta that the preset targets were inserted once (data-model.md §4).
	MetaKeyPresetsSeeded = "presets_seeded"

	targetPurgeWait = 10 * time.Second

	scopeAll      = "all"
	scopeSelected = "selected"
)

// ErrTargetNotFound maps to HTTP 404 TARGET_NOT_FOUND.
var ErrTargetNotFound = errors.New("ping target not found")

// PresetPingTarget is one of the preset ICMP targets applied to all machines.
type PresetPingTarget struct {
	Name    string
	Address string
}

// PresetPingTargets lists the 9 three-ISP presets in sort order (data-model.md §4, AC-30).
var PresetPingTargets = []PresetPingTarget{
	{"北京电信", "106.37.71.253"},
	{"北京联通", "123.125.81.6"},
	{"北京移动", "221.179.155.161"},
	{"上海电信", "202.96.209.133"},
	{"上海联通", "210.22.97.1"},
	{"上海移动", "211.136.112.200"},
	{"广州电信", "202.96.128.86"},
	{"广州联通", "210.21.196.6"},
	{"广州移动", "211.136.192.6"},
}

// SeedPresetTargets inserts the preset targets the first time a database is used. Later calls do
// nothing, even after every preset was edited or deleted (AC-30, AC-48).
func (s *Service) SeedPresetTargets(ctx context.Context) error {
	now := s.cfg.Now().UTC()
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin preset targets tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"INSERT INTO system_meta (key, value, updated_at) VALUES (?, '1', ?) ON CONFLICT(key) DO NOTHING",
		MetaKeyPresetsSeeded, now.Unix(),
	)
	if err != nil {
		return fmt.Errorf("mark presets seeded: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	for i, p := range PresetPingTargets {
		id, err := GenerateUUIDv7(now.Add(time.Duration(i) * time.Millisecond))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
			 VALUES (?, ?, 'icmp', ?, NULL, 1, 0, 'all', ?, ?, ?)`,
			id, p.Name, p.Address, i+1, now.Unix(), now.Unix(),
		); err != nil {
			return fmt.Errorf("insert preset target %s: %w", p.Name, err)
		}
	}
	return tx.Commit()
}

// pingTargetRequest is the body of both POST and PATCH /api/v1/admin/ping-targets.
type pingTargetRequest struct {
	Name       optionalField[string]   `json:"name"`
	Type       optionalField[string]   `json:"type"`
	Address    optionalField[string]   `json:"address"`
	Port       optionalField[int]      `json:"port"`
	Enabled    optionalField[bool]     `json:"enabled"`
	Scope      optionalField[string]   `json:"scope"`
	MachineIDs optionalField[[]string] `json:"machine_ids"`
	SortOrder  optionalField[int]      `json:"sort_order"`
}

// changesScope reports whether the request touches the set of machines the target applies to.
func (r pingTargetRequest) changesScope() bool { return r.Scope.Set || r.MachineIDs.Set }

func (r pingTargetRequest) empty() bool {
	return !r.Name.Set && !r.Type.Set && !r.Address.Set && !r.Port.Set && !r.Enabled.Set &&
		!r.SortOrder.Set && !r.changesScope()
}

// applyTo merges the request into t and validates the result (AC-31, AC-32). Whether the machine IDs
// exist is checked when they are written.
func (r pingTargetRequest) applyTo(t *AdminPingTarget) error {
	for _, f := range []struct {
		name string
		null bool
	}{
		{"name", r.Name.Null}, {"type", r.Type.Null}, {"address", r.Address.Null}, {"enabled", r.Enabled.Null},
		{"scope", r.Scope.Null}, {"machine_ids", r.MachineIDs.Null}, {"sort_order", r.SortOrder.Null},
	} {
		if f.null {
			return &ValidationError{Field: f.name, Message: f.name + " 不能为 null"}
		}
	}

	if r.Name.Set {
		name, err := validateDisplayName(r.Name.Val, "目标名称")
		if err != nil {
			return err
		}
		t.Name = name
	}
	if r.Type.Set {
		t.Type = r.Type.Val
	}
	if t.Type != protocol.ProbeTypeICMP && t.Type != protocol.ProbeTypeTCP {
		return &ValidationError{Field: "type", Message: "类型必须为 icmp 或 tcp"}
	}
	if r.Address.Set {
		t.Address = r.Address.Val
	}
	if !protocol.IsValidPingAddress(t.Address) {
		return &ValidationError{Field: "address", Message: "地址格式不合法,需为有效 IPv4、IPv6 或域名"}
	}

	if r.Port.Set {
		t.Port = nil
		if !r.Port.Null {
			t.Port = &r.Port.Val
		}
	} else if t.Type == protocol.ProbeTypeICMP {
		t.Port = nil // switching from TCP without mentioning the port drops it
	}
	if t.Type == protocol.ProbeTypeICMP && t.Port != nil {
		return &ValidationError{Field: "port", Message: "ICMP 目标不能填写端口"}
	}
	if t.Type == protocol.ProbeTypeTCP && (t.Port == nil || *t.Port < 1 || *t.Port > 65535) {
		return &ValidationError{Field: "port", Message: "TCP 目标端口必须在 1 到 65535 之间"}
	}

	if r.Enabled.Set {
		t.Enabled = r.Enabled.Val
	}
	if r.SortOrder.Set {
		t.SortOrder = r.SortOrder.Val
	}

	if !r.changesScope() {
		return nil
	}
	if r.Scope.Set {
		t.Scope = r.Scope.Val
	}
	switch t.Scope {
	case scopeAll:
		if len(r.MachineIDs.Val) > 0 {
			return &ValidationError{Field: "machine_ids", Message: "应用到全部机器时不能指定机器"}
		}
		t.MachineIDs = nil
	case scopeSelected:
		if r.MachineIDs.Set {
			t.MachineIDs = r.MachineIDs.Val
		}
		if len(t.MachineIDs) == 0 {
			return &ValidationError{Field: "machine_ids", Message: "指定机器范围至少需要选择一台机器"}
		}
		seen := make(map[string]struct{}, len(t.MachineIDs))
		for _, id := range t.MachineIDs {
			if _, dup := seen[id]; dup {
				return &ValidationError{Field: "machine_ids", Message: "machine_ids 包含重复的机器"}
			}
			seen[id] = struct{}{}
		}
	default:
		return &ValidationError{Field: "scope", Message: "应用范围必须为 all 或 selected"}
	}
	return nil
}

func (s *Service) createPingTarget(ctx context.Context, req pingTargetRequest) (AdminPingTarget, error) {
	for _, f := range []struct {
		name string
		set  bool
	}{{"name", req.Name.Set}, {"type", req.Type.Set}, {"address", req.Address.Set}, {"scope", req.Scope.Set}} {
		if !f.set {
			return AdminPingTarget{}, &ValidationError{Field: f.name, Message: "缺少必填字段 " + f.name}
		}
	}
	t := AdminPingTarget{Enabled: true}
	if err := req.applyTo(&t); err != nil {
		return AdminPingTarget{}, err
	}

	now := s.cfg.Now().UTC()
	id, err := GenerateUUIDv7(now)
	if err != nil {
		return AdminPingTarget{}, err
	}

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return AdminPingTarget{}, fmt.Errorf("begin create ping target tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if !req.SortOrder.Set {
		if err := tx.QueryRowContext(ctx,
			"SELECT COALESCE(MAX(sort_order), 0) + 1 FROM ping_targets WHERE deleting = 0",
		).Scan(&t.SortOrder); err != nil {
			return AdminPingTarget{}, fmt.Errorf("compute next target sort_order: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		id, t.Name, t.Type, t.Address, t.Port, boolToInt(t.Enabled), t.Scope, t.SortOrder, now.Unix(), now.Unix(),
	); err != nil {
		return AdminPingTarget{}, fmt.Errorf("insert ping target: %w", err)
	}
	if err := replaceTargetMachines(ctx, tx, id, t.MachineIDs); err != nil {
		return AdminPingTarget{}, err
	}
	created, err := queryAdminPingTarget(ctx, tx, id)
	if err != nil {
		return AdminPingTarget{}, err
	}
	if err := tx.Commit(); err != nil {
		return AdminPingTarget{}, fmt.Errorf("commit create ping target: %w", err)
	}

	s.syncTargetsToAgents(created)
	return created, nil
}

func (s *Service) updatePingTarget(ctx context.Context, id string, req pingTargetRequest) (AdminPingTarget, error) {
	if req.empty() {
		return AdminPingTarget{}, &ValidationError{Message: "至少需要提供一个要修改的字段"}
	}

	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return AdminPingTarget{}, fmt.Errorf("begin update ping target tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	before, err := queryAdminPingTarget(ctx, tx, id)
	if err != nil {
		return AdminPingTarget{}, err
	}
	t := before
	if err := req.applyTo(&t); err != nil {
		return AdminPingTarget{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE ping_targets
		 SET name = ?, type = ?, address = ?, port = ?, enabled = ?, scope = ?, sort_order = ?, updated_at = ?
		 WHERE id = ?`,
		t.Name, t.Type, t.Address, t.Port, boolToInt(t.Enabled), t.Scope, t.SortOrder, s.cfg.Now().UTC().Unix(), id,
	); err != nil {
		return AdminPingTarget{}, fmt.Errorf("update ping target %s: %w", id, err)
	}
	if req.changesScope() {
		if err := replaceTargetMachines(ctx, tx, id, t.MachineIDs); err != nil {
			return AdminPingTarget{}, err
		}
	}
	after, err := queryAdminPingTarget(ctx, tx, id)
	if err != nil {
		return AdminPingTarget{}, err
	}
	if err := tx.Commit(); err != nil {
		return AdminPingTarget{}, fmt.Errorf("commit update ping target %s: %w", id, err)
	}

	// Machines leaving the scope must stop probing too, so notify the union of both scopes (AC-33).
	s.syncTargetsToAgents(before, after)
	return after, nil
}

// deletePingTarget hides the target, stops its probes, then purges its history (data-model.md §3.3, AC-38).
func (s *Service) deletePingTarget(ctx context.Context, id string) error {
	tx, err := s.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete ping target tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	target, err := queryAdminPingTarget(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE ping_targets SET deleting = 1, enabled = 0, updated_at = ? WHERE id = ?",
		s.cfg.Now().UTC().Unix(), id,
	); err != nil {
		return fmt.Errorf("mark ping target deleting: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit ping target tombstone: %w", err)
	}

	s.syncTargetsToAgents(target)

	// The target is already gone for every reader. Years of history can take longer to purge than the HTTP
	// write timeout allows, so stop waiting after a while and let it finish in the background. The purge
	// ignores client disconnects, and ResumePendingDeletions picks it up after a restart.
	done := make(chan error, 1)
	go func() {
		err := s.purgeTombstonedTarget(context.WithoutCancel(ctx), id)
		if err != nil {
			s.logger.Error("purge ping target failed; it resumes on next start", slog.String("target_id", id), slog.Any("error", err))
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(targetPurgeWait):
		return nil
	}
}

// purgeTombstonedTarget batch-deletes the target's rows by primary-key prefix (machine_id, target_id),
// then removes the target itself. Raw rows go first so a concurrent rollup cannot recreate purged buckets.
func (s *Service) purgeTombstonedTarget(ctx context.Context, targetID string) error {
	machineIDs, err := s.queryIDs(ctx, "SELECT id FROM machines")
	if err != nil {
		return err
	}
	for _, table := range pingHistoryTables {
		query := fmt.Sprintf(
			`DELETE FROM %s
			 WHERE machine_id = ? AND target_id = ?
			   AND bucket_ts IN (
			       SELECT bucket_ts FROM %s
			       WHERE machine_id = ? AND target_id = ?
			       ORDER BY bucket_ts ASC
			       LIMIT ?
			   )`,
			table, table,
		)
		for _, mid := range machineIDs {
			for {
				res, err := s.store.Writer.ExecContext(ctx, query, mid, targetID, mid, targetID, s.cfg.DeleteBatchSize)
				if err != nil {
					return fmt.Errorf("purge %s for target %s: %w", table, targetID, err)
				}
				if n, _ := res.RowsAffected(); n < int64(s.cfg.DeleteBatchSize) {
					break
				}
			}
		}
	}
	if _, err := s.store.Writer.ExecContext(ctx, "DELETE FROM ping_targets WHERE id = ? AND deleting = 1", targetID); err != nil {
		return fmt.Errorf("delete ping_targets row %s: %w", targetID, err)
	}
	return nil
}

// replaceTargetMachines rewrites the explicit machine list of a target. An unknown or deleting machine
// is a validation error (AC-32).
func replaceTargetMachines(ctx context.Context, tx *sql.Tx, targetID string, machineIDs []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM ping_target_machines WHERE target_id = ?", targetID); err != nil {
		return fmt.Errorf("clear target machines: %w", err)
	}
	for _, mid := range machineIDs {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO ping_target_machines (target_id, machine_id)
			 SELECT ?, id FROM machines WHERE id = ? AND deleting = 0`,
			targetID, mid,
		)
		if err != nil {
			return fmt.Errorf("insert target machine: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return &ValidationError{Field: "machine_ids", Message: "machine_ids 包含不存在的机器"}
		}
	}
	return nil
}

// syncTargetsToAgents pushes a fresh targets_sync to every online Agent covered by any of the given
// targets (AC-33). Each Agent is served on its own goroutine so a stalled one cannot delay the others.
func (s *Service) syncTargetsToAgents(changed ...AdminPingTarget) {
	s.targetsRevision.Add(1)

	covers := func(machineID string) bool {
		return slices.ContainsFunc(changed, func(t AdminPingTarget) bool {
			return t.Scope == scopeAll || slices.Contains(t.MachineIDs, machineID)
		})
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, rt := range s.runtime {
		// A connection that has not finished hello yet reads the committed list right after it does.
		if ac := rt.activeConn; ac != nil && ac.isHelloDone() && covers(id) {
			go func() {
				if err := s.pushTargets(context.Background(), ac); err != nil {
					s.logger.Warn("push targets_sync failed; closing so the agent reconnects",
						slog.String("machine_id", ac.machineID),
						slog.Any("error", err),
					)
					ac.closeWithCode(1001, "targets_sync_failed")
				}
			}()
		}
	}
}

// pushTargets sends the machine's current effective target list. targetsMu covers both the read and the
// write, so when pushes overlap the last frame on the wire always carries the newest list.
func (s *Service) pushTargets(ctx context.Context, ac *agentConn) error {
	ac.targetsMu.Lock()
	defer ac.targetsMu.Unlock()

	targets, err := s.queryEffectiveAgentPingTargets(ctx, ac.machineID)
	if err != nil {
		return err
	}
	return ac.writeEnvelope(protocol.TypeTargetsSync, s.cfg.Now().UTC().Unix(), protocol.TargetsSyncPayload{
		Revision: s.targetsRevision.Load(),
		Targets:  targets,
	})
}
