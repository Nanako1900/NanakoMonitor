package machines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

// machineRow mirrors a row from the SQLite machines table.
type machineRow struct {
	ID            string
	Name          string
	KeyHash       string
	IsPublic      bool
	Deleting      bool
	SortOrder     int
	AgentVersion  *string
	IPv4          *string
	IPv6          *string
	OSName        *string
	KernelVersion *string
	Arch          *string
	CPUModel      *string
	CPUCores      *int
	VirtType      *string
	LastSeenAt    *int64
	KeyRotatedAt  int64
	CreatedAt     int64
	UpdatedAt     int64
}

func (r machineRow) systemInfo() *protocol.SystemInfo {
	if r.OSName == nil || r.KernelVersion == nil || r.Arch == nil || r.CPUModel == nil || r.CPUCores == nil || r.VirtType == nil {
		return nil
	}
	return &protocol.SystemInfo{
		OSName:        *r.OSName,
		KernelVersion: *r.KernelVersion,
		Arch:          *r.Arch,
		CPUModel:      *r.CPUModel,
		CPUCores:      *r.CPUCores,
		VirtType:      *r.VirtType,
	}
}

const selectMachineColumns = `
	id, name, key_hash, is_public, deleting, sort_order,
	agent_version, ipv4, ipv6,
	os_name, kernel_version, arch, cpu_model, cpu_cores, virt_type,
	last_seen_at, key_rotated_at, created_at, updated_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMachineRow(sc rowScanner) (machineRow, error) {
	var r machineRow
	var isPublicInt, deletingInt int
	var agentVer, ipv4, ipv6 sql.NullString
	var osName, kernelVer, arch, cpuModel, virtType sql.NullString
	var cpuCores, lastSeen sql.NullInt64

	err := sc.Scan(
		&r.ID,
		&r.Name,
		&r.KeyHash,
		&isPublicInt,
		&deletingInt,
		&r.SortOrder,
		&agentVer,
		&ipv4,
		&ipv6,
		&osName,
		&kernelVer,
		&arch,
		&cpuModel,
		&cpuCores,
		&virtType,
		&lastSeen,
		&r.KeyRotatedAt,
		&r.CreatedAt,
		&r.UpdatedAt,
	)
	if err != nil {
		return machineRow{}, err
	}

	r.IsPublic = isPublicInt != 0
	r.Deleting = deletingInt != 0
	r.AgentVersion = nullStringPtr(agentVer)
	r.IPv4 = nullStringPtr(ipv4)
	r.IPv6 = nullStringPtr(ipv6)
	r.OSName = nullStringPtr(osName)
	r.KernelVersion = nullStringPtr(kernelVer)
	r.Arch = nullStringPtr(arch)
	r.CPUModel = nullStringPtr(cpuModel)
	if cpuCores.Valid {
		v := int(cpuCores.Int64)
		r.CPUCores = &v
	}
	r.VirtType = nullStringPtr(virtType)
	if lastSeen.Valid {
		v := lastSeen.Int64
		r.LastSeenAt = &v
	}
	return r, nil
}

func nullStringPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Service) queryMachinesFromDB(ctx context.Context, publicOnly bool) ([]machineRow, error) {
	query := "SELECT " + selectMachineColumns + " FROM machines WHERE deleting = 0"
	if publicOnly {
		query += " AND is_public = 1"
	}
	query += " ORDER BY sort_order ASC, created_at ASC, id ASC"

	rows, err := s.store.Reader.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("query machines: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []machineRow
	for rows.Next() {
		r, err := scanMachineRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan machine row: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate machines: %w", err)
	}
	return out, nil
}

func (s *Service) queryMachineByIDFromDB(ctx context.Context, dbConn *sql.DB, machineID string, publicOnly bool) (machineRow, error) {
	query := "SELECT " + selectMachineColumns + " FROM machines WHERE id = ? AND deleting = 0"
	if publicOnly {
		query += " AND is_public = 1"
	}
	r, err := scanMachineRow(dbConn.QueryRowContext(ctx, query, machineID))
	if errors.Is(err, sql.ErrNoRows) {
		return machineRow{}, ErrMachineNotFound
	}
	if err != nil {
		return machineRow{}, fmt.Errorf("query machine %s: %w", machineID, err)
	}
	return r, nil
}

func (s *Service) queryMachineByKeyHash(ctx context.Context, keyHash string) (machineRow, error) {
	query := "SELECT " + selectMachineColumns + " FROM machines WHERE key_hash = ? AND deleting = 0"
	r, err := scanMachineRow(s.store.Reader.QueryRowContext(ctx, query, keyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return machineRow{}, ErrMachineNotFound
	}
	if err != nil {
		return machineRow{}, fmt.Errorf("query machine by key_hash: %w", err)
	}
	return r, nil
}

// queryEffectivePublicPingTargets returns enabled, non-deleting Ping targets covering machineID,
// ordered by sort_order ASC, created_at ASC, id ASC (openapi.yaml getPublicMachine, AC-37, AC-40).
func (s *Service) queryEffectivePublicPingTargets(ctx context.Context, machineID string) ([]PublicPingTarget, error) {
	rows, err := s.store.Reader.QueryContext(
		ctx,
		`SELECT pt.id, pt.name, pt.type, pt.sort_order
		 FROM ping_targets pt
		 WHERE pt.deleting = 0
		   AND pt.enabled = 1
		   AND (
		       pt.scope = 'all'
		       OR EXISTS (
		           SELECT 1 FROM ping_target_machines ptm
		           WHERE ptm.target_id = pt.id AND ptm.machine_id = ?
		       )
		   )
		 ORDER BY pt.sort_order ASC, pt.created_at ASC, pt.id ASC`,
		machineID,
	)
	if err != nil {
		return nil, fmt.Errorf("query public ping targets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]PublicPingTarget, 0)
	for rows.Next() {
		var t PublicPingTarget
		if err := rows.Scan(&t.ID, &t.Name, &t.Type, &t.SortOrder); err != nil {
			return nil, fmt.Errorf("scan public ping target: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate public ping targets: %w", err)
	}
	return out, nil
}

// queryEffectiveAdminPingTargets returns full configuration of enabled, non-deleting Ping targets
// covering machineID, ordered by sort_order ASC, created_at ASC, id ASC (openapi.yaml getAdminMachine).
func (s *Service) queryEffectiveAdminPingTargets(ctx context.Context, machineID string) ([]AdminPingTarget, error) {
	rows, err := s.store.Reader.QueryContext(
		ctx,
		`SELECT pt.id, pt.name, pt.type, pt.address, pt.port, pt.enabled, pt.scope, pt.sort_order, pt.created_at, pt.updated_at
		 FROM ping_targets pt
		 WHERE pt.deleting = 0
		   AND pt.enabled = 1
		   AND (
		       pt.scope = 'all'
		       OR EXISTS (
		           SELECT 1 FROM ping_target_machines ptm
		           WHERE ptm.target_id = pt.id AND ptm.machine_id = ?
		       )
		   )
		 ORDER BY pt.sort_order ASC, pt.created_at ASC, pt.id ASC`,
		machineID,
	)
	if err != nil {
		return nil, fmt.Errorf("query admin ping targets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]AdminPingTarget, 0)
	var selectedIdx []int
	for rows.Next() {
		var t AdminPingTarget
		var port sql.NullInt64
		var enabledInt int
		var createdAt, updatedAt int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Type, &t.Address, &port, &enabledInt, &t.Scope, &t.SortOrder, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan admin ping target: %w", err)
		}
		if port.Valid {
			p := int(port.Int64)
			t.Port = &p
		}
		t.Enabled = enabledInt != 0
		t.MachineIDs = []string{}
		t.CreatedAt = formatRFC3339(createdAt)
		t.UpdatedAt = formatRFC3339(updatedAt)
		if t.Scope == "selected" {
			selectedIdx = append(selectedIdx, len(out))
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate admin ping targets: %w", err)
	}

	for _, idx := range selectedIdx {
		mRows, err := s.store.Reader.QueryContext(
			ctx,
			`SELECT ptm.machine_id
			 FROM ping_target_machines ptm
			 JOIN machines m ON m.id = ptm.machine_id
			 WHERE ptm.target_id = ? AND m.deleting = 0
			 ORDER BY m.sort_order ASC, m.created_at ASC, m.id ASC`,
			out[idx].ID,
		)
		if err != nil {
			return nil, fmt.Errorf("query target machine_ids: %w", err)
		}
		ids := make([]string, 0)
		for mRows.Next() {
			var mid string
			if scanErr := mRows.Scan(&mid); scanErr != nil {
				_ = mRows.Close()
				return nil, fmt.Errorf("scan target machine_id: %w", scanErr)
			}
			ids = append(ids, mid)
		}
		if err := mRows.Err(); err != nil {
			_ = mRows.Close()
			return nil, fmt.Errorf("iterate target machine_ids: %w", err)
		}
		_ = mRows.Close()
		out[idx].MachineIDs = ids
	}

	return out, nil
}

// queryEffectiveAgentPingTargets returns the minimal protocol.PingTarget list pushed to Agent via targets_sync (AC-44).
func (s *Service) queryEffectiveAgentPingTargets(ctx context.Context, machineID string) ([]protocol.PingTarget, error) {
	rows, err := s.store.Reader.QueryContext(
		ctx,
		`SELECT pt.id, pt.type, pt.address, pt.port
		 FROM ping_targets pt
		 WHERE pt.deleting = 0
		   AND pt.enabled = 1
		   AND (
		       pt.scope = 'all'
		       OR EXISTS (
		           SELECT 1 FROM ping_target_machines ptm
		           WHERE ptm.target_id = pt.id AND ptm.machine_id = ?
		       )
		   )
		 ORDER BY pt.sort_order ASC, pt.created_at ASC, pt.id ASC`,
		machineID,
	)
	if err != nil {
		return nil, fmt.Errorf("query agent targets_sync: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]protocol.PingTarget, 0)
	for rows.Next() {
		var t protocol.PingTarget
		var port sql.NullInt64
		if err := rows.Scan(&t.TargetID, &t.Type, &t.Address, &port); err != nil {
			return nil, fmt.Errorf("scan agent target: %w", err)
		}
		if port.Valid {
			p := int(port.Int64)
			t.Port = &p
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent targets: %w", err)
	}
	return out, nil
}

// persistHelloToDB updates the machine's static system info, dual-stack IPs, agent version, and last_seen_at.
func (s *Service) persistHelloToDB(ctx context.Context, machineID string, hello protocol.HelloPayload, nowUnix int64) error {
	_, err := s.store.Writer.ExecContext(
		ctx,
		`UPDATE machines
		 SET agent_version = ?,
		     ipv4 = ?,
		     ipv6 = ?,
		     os_name = ?,
		     kernel_version = ?,
		     arch = ?,
		     cpu_model = ?,
		     cpu_cores = ?,
		     virt_type = ?,
		     last_seen_at = ?,
		     updated_at = ?
		 WHERE id = ? AND deleting = 0`,
		hello.AgentVersion,
		hello.IPv4,
		hello.IPv6,
		hello.SystemInfo.OSName,
		hello.SystemInfo.KernelVersion,
		hello.SystemInfo.Arch,
		hello.SystemInfo.CPUModel,
		hello.SystemInfo.CPUCores,
		hello.SystemInfo.VirtType,
		nowUnix,
		nowUnix,
		machineID,
	)
	if err != nil {
		return fmt.Errorf("persist hello for machine %s: %w", machineID, err)
	}
	return nil
}

// flushLastSeenToDB persists the latest in-memory last_seen_at (and optional disks_snapshot) on disconnect/offline.
func (s *Service) flushLastSeenToDB(ctx context.Context, machineID string, lastSeenUnix int64, disks []protocol.DiskMountUsage) {
	if lastSeenUnix <= 0 {
		return
	}
	var disksJSON any
	if disks != nil {
		if raw, err := json.Marshal(disks); err == nil {
			disksJSON = string(raw)
		}
	}
	if disksJSON != nil {
		_, _ = s.store.Writer.ExecContext(
			ctx,
			`UPDATE machines
			 SET last_seen_at = CASE WHEN last_seen_at IS NULL OR last_seen_at < ? THEN ? ELSE last_seen_at END,
			     disks_snapshot = ?
			 WHERE id = ? AND deleting = 0`,
			lastSeenUnix, lastSeenUnix, disksJSON, machineID,
		)
		return
	}
	_, _ = s.store.Writer.ExecContext(
		ctx,
		`UPDATE machines
		 SET last_seen_at = CASE WHEN last_seen_at IS NULL OR last_seen_at < ? THEN ? ELSE last_seen_at END
		 WHERE id = ? AND deleting = 0`,
		lastSeenUnix, lastSeenUnix, machineID,
	)
}

var metricsHistoryTables = []string{"metrics_30s", "metrics_5m", "metrics_1h"}
var pingHistoryTables = []string{"ping_1m", "ping_5m", "ping_1h"}

// purgeTombstonedMachineData executes Step 3 of data-model.md §3.3:
// batch-deletes all 6 WITHOUT ROWID time-series tables by primary-key prefix (<= deleteBatchSize rows
// per write transaction) and then physically deletes the machines row (cascading ping_target_machines).
func (s *Service) purgeTombstonedMachineData(ctx context.Context, machineID string) error {
	batchSize := s.cfg.DeleteBatchSize
	if batchSize <= 0 {
		batchSize = defaultDeleteBatchSize
	}

	for _, table := range metricsHistoryTables {
		query := fmt.Sprintf(
			`DELETE FROM %s
			 WHERE machine_id = ?
			   AND bucket_ts IN (
			       SELECT bucket_ts FROM %s
			       WHERE machine_id = ?
			       ORDER BY bucket_ts ASC
			       LIMIT ?
			   )`,
			table, table,
		)
		for {
			res, err := s.store.Writer.ExecContext(ctx, query, machineID, machineID, batchSize)
			if err != nil {
				return fmt.Errorf("purge %s for machine %s: %w", table, machineID, err)
			}
			affected, _ := res.RowsAffected()
			if affected == 0 {
				break
			}
		}
	}

	for _, table := range pingHistoryTables {
		query := fmt.Sprintf(
			`DELETE FROM %s
			 WHERE machine_id = ?
			   AND (target_id, bucket_ts) IN (
			       SELECT target_id, bucket_ts FROM %s
			       WHERE machine_id = ?
			       ORDER BY target_id ASC, bucket_ts ASC
			       LIMIT ?
			   )`,
			table, table,
		)
		for {
			res, err := s.store.Writer.ExecContext(ctx, query, machineID, machineID, batchSize)
			if err != nil {
				return fmt.Errorf("purge %s for machine %s: %w", table, machineID, err)
			}
			affected, _ := res.RowsAffected()
			if affected == 0 {
				break
			}
		}
	}

	if _, err := s.store.Writer.ExecContext(ctx, "DELETE FROM machines WHERE id = ? AND deleting = 1", machineID); err != nil {
		return fmt.Errorf("delete machines row %s: %w", machineID, err)
	}
	return nil
}
