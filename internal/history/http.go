package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
)

// RegisterPublicRoutes registers public metrics and ping history endpoints onto the outer ServeMux
// via server.WithPublicRoutes. Never register /api/v1/admin/* endpoints here.
func (s *Service) RegisterPublicRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/public/machines/{machine_id}/metrics", withGzip(http.HandlerFunc(s.HandleGetPublicMachineMetrics)))
	mux.Handle("GET /api/v1/public/machines/{machine_id}/ping", withGzip(http.HandlerFunc(s.HandleGetPublicMachinePing)))
}

// RegisterAdminRoutes registers authenticated admin metrics and ping history endpoints onto the
// RequireAdmin-protected adminMux via server.WithAdminRoutes.
func (s *Service) RegisterAdminRoutes(adminMux *http.ServeMux, _ *auth.Service) {
	adminMux.Handle("GET /api/v1/admin/machines/{machine_id}/metrics", withGzip(http.HandlerFunc(s.HandleGetAdminMachineMetrics)))
	adminMux.Handle("GET /api/v1/admin/machines/{machine_id}/ping", withGzip(http.HandlerFunc(s.HandleGetAdminMachinePing)))
}

// HandleGetPublicMachineMetrics handles GET /api/v1/public/machines/{machine_id}/metrics (AC-27, AC-29, AC-39, AC-40, AC-41).
func (s *Service) HandleGetPublicMachineMetrics(w http.ResponseWriter, r *http.Request) {
	s.handleGetMachineMetrics(w, r, true)
}

// HandleGetAdminMachineMetrics handles GET /api/v1/admin/machines/{machine_id}/metrics (AC-27, AC-41).
func (s *Service) HandleGetAdminMachineMetrics(w http.ResponseWriter, r *http.Request) {
	s.handleGetMachineMetrics(w, r, false)
}

// HandleGetPublicMachinePing handles GET /api/v1/public/machines/{machine_id}/ping (AC-27, AC-36, AC-37, AC-40, AC-41).
func (s *Service) HandleGetPublicMachinePing(w http.ResponseWriter, r *http.Request) {
	s.handleGetMachinePing(w, r, true)
}

// HandleGetAdminMachinePing handles GET /api/v1/admin/machines/{machine_id}/ping (AC-27, AC-37, AC-41).
func (s *Service) HandleGetAdminMachinePing(w http.ResponseWriter, r *http.Request) {
	s.handleGetMachinePing(w, r, false)
}

func (s *Service) handleGetMachineMetrics(w http.ResponseWriter, r *http.Request, publicOnly bool) {
	resp, err := s.QueryMetricsHistory(r.Context(), r.PathValue("machine_id"), r.URL.Query().Get("range"), publicOnly)
	s.writeHistory(w, r, "读取历史指标数据失败", resp, err)
}

func (s *Service) handleGetMachinePing(w http.ResponseWriter, r *http.Request, publicOnly bool) {
	q := r.URL.Query()
	resp, err := s.QueryPingHistory(r.Context(), r.PathValue("machine_id"), q.Get("range"), q.Get("target_id"), publicOnly)
	s.writeHistory(w, r, "读取 Ping 历史数据失败", resp, err)
}

func (s *Service) writeHistory(w http.ResponseWriter, r *http.Request, failMessage string, resp any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, resp)
	case errors.Is(err, ErrInvalidRange):
		writeErrorJSON(w, http.StatusBadRequest, "INVALID_RANGE", "range 必须为 1h、6h、24h、7d、30d 或 1y 之一")
	case errors.Is(err, ErrMachineNotFound):
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在")
	default:
		s.logger.ErrorContext(r.Context(), "query machine history failed",
			slog.String("path", r.URL.Path),
			slog.String("range", r.URL.Query().Get("range")),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", failMessage)
	}
}

// QueryMetricsHistory validates range, verifies machine visibility (enforcing is_public = 1 when publicOnly
// is true per AC-40 / AC-41), and scans the routed WITHOUT ROWID time-series table in ascending timestamp order.
func (s *Service) QueryMetricsHistory(ctx context.Context, machineID, rawRange string, publicOnly bool) (MetricsHistoryResponse, error) {
	spec, err := ParseRange(rawRange)
	if err != nil {
		return MetricsHistoryResponse{}, err
	}

	if err := s.verifyMachineVisible(ctx, machineID, publicOnly); err != nil {
		return MetricsHistoryResponse{}, err
	}

	nowUnix := s.cfg.Now().UTC().Unix()
	toTS := AlignBucket(nowUnix, spec.MetricsStepSec)
	fromTS := toTS - spec.SpanSec

	expectedCap := int(spec.SpanSec / spec.MetricsStepSec)
	series := NewMetricsColumnarSeries(expectedCap)

	if !spec.Aggregated {
		rows, qErr := s.store.Reader.QueryContext(
			ctx,
			`SELECT
				bucket_ts,
				cpu_pct, load_1, load_5, load_15,
				mem_used_bytes, mem_total_bytes,
				swap_used_bytes, swap_total_bytes,
				disk_used_bytes, disk_total_bytes,
				disk_read_bps, disk_write_bps,
				net_rx_bps, net_tx_bps,
				tcp_conns, udp_conns, process_count
			 FROM metrics_30s
			 WHERE machine_id = ? AND bucket_ts > ? AND bucket_ts <= ?
			 ORDER BY bucket_ts ASC`,
			machineID, fromTS, toTS,
		)
		if qErr != nil {
			return MetricsHistoryResponse{}, fmt.Errorf("query metrics_30s history: %w", qErr)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			var (
				ts                         int64
				cpu, l1, l5, l15           float64
				memU, memT, swapU, swapT   int64
				diskU, diskT, diskR, diskW int64
				netRx, netTx               int64
				tcpC, udpC, procC          int
			)
			if sErr := rows.Scan(
				&ts,
				&cpu, &l1, &l5, &l15,
				&memU, &memT,
				&swapU, &swapT,
				&diskU, &diskT,
				&diskR, &diskW,
				&netRx, &netTx,
				&tcpC, &udpC, &procC,
			); sErr != nil {
				return MetricsHistoryResponse{}, fmt.Errorf("scan metrics_30s row: %w", sErr)
			}
			// Per openapi.yaml MetricsColumnarSeries: at 30s resolution, *_max_* equals the raw sample value.
			series.Timestamps = append(series.Timestamps, ts)
			series.CPUPct = append(series.CPUPct, cpu)
			series.CPUMaxPct = append(series.CPUMaxPct, cpu)
			series.Load1 = append(series.Load1, l1)
			series.Load5 = append(series.Load5, l5)
			series.Load15 = append(series.Load15, l15)
			series.MemUsedBytes = append(series.MemUsedBytes, memU)
			series.MemTotalBytes = append(series.MemTotalBytes, memT)
			series.SwapUsedBytes = append(series.SwapUsedBytes, swapU)
			series.SwapTotalBytes = append(series.SwapTotalBytes, swapT)
			series.DiskUsedBytes = append(series.DiskUsedBytes, diskU)
			series.DiskTotalBytes = append(series.DiskTotalBytes, diskT)
			series.DiskReadBPS = append(series.DiskReadBPS, diskR)
			series.DiskWriteBPS = append(series.DiskWriteBPS, diskW)
			series.NetRxBPS = append(series.NetRxBPS, netRx)
			series.NetRxMaxBPS = append(series.NetRxMaxBPS, netRx)
			series.NetTxBPS = append(series.NetTxBPS, netTx)
			series.NetTxMaxBPS = append(series.NetTxMaxBPS, netTx)
			series.TCPConns = append(series.TCPConns, tcpC)
			series.UDPConns = append(series.UDPConns, udpC)
			series.ProcessCount = append(series.ProcessCount, procC)
		}
		if rErr := rows.Err(); rErr != nil {
			return MetricsHistoryResponse{}, fmt.Errorf("iterate metrics_30s rows: %w", rErr)
		}
	} else {
		query := fmt.Sprintf(
			`SELECT
				bucket_ts,
				cpu_pct, cpu_max_pct, load_1, load_5, load_15,
				mem_used_bytes, mem_total_bytes,
				swap_used_bytes, swap_total_bytes,
				disk_used_bytes, disk_total_bytes,
				disk_read_bps, disk_write_bps,
				net_rx_bps, net_rx_max_bps,
				net_tx_bps, net_tx_max_bps,
				tcp_conns, udp_conns, process_count
			 FROM %s
			 WHERE machine_id = ? AND bucket_ts > ? AND bucket_ts <= ?
			 ORDER BY bucket_ts ASC`,
			spec.MetricsTable,
		)
		rows, qErr := s.store.Reader.QueryContext(ctx, query, machineID, fromTS, toTS)
		if qErr != nil {
			return MetricsHistoryResponse{}, fmt.Errorf("query %s history: %w", spec.MetricsTable, qErr)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			var (
				ts                               int64
				cpu, cpuMax, l1, l5, l15         float64
				memU, memT, swapU, swapT         int64
				diskU, diskT, diskR, diskW       int64
				netRx, netRxMax, netTx, netTxMax int64
				tcpC, udpC, procC                int
			)
			if sErr := rows.Scan(
				&ts,
				&cpu, &cpuMax, &l1, &l5, &l15,
				&memU, &memT,
				&swapU, &swapT,
				&diskU, &diskT,
				&diskR, &diskW,
				&netRx, &netRxMax,
				&netTx, &netTxMax,
				&tcpC, &udpC, &procC,
			); sErr != nil {
				return MetricsHistoryResponse{}, fmt.Errorf("scan %s row: %w", spec.MetricsTable, sErr)
			}
			series.Timestamps = append(series.Timestamps, ts)
			series.CPUPct = append(series.CPUPct, cpu)
			series.CPUMaxPct = append(series.CPUMaxPct, cpuMax)
			series.Load1 = append(series.Load1, l1)
			series.Load5 = append(series.Load5, l5)
			series.Load15 = append(series.Load15, l15)
			series.MemUsedBytes = append(series.MemUsedBytes, memU)
			series.MemTotalBytes = append(series.MemTotalBytes, memT)
			series.SwapUsedBytes = append(series.SwapUsedBytes, swapU)
			series.SwapTotalBytes = append(series.SwapTotalBytes, swapT)
			series.DiskUsedBytes = append(series.DiskUsedBytes, diskU)
			series.DiskTotalBytes = append(series.DiskTotalBytes, diskT)
			series.DiskReadBPS = append(series.DiskReadBPS, diskR)
			series.DiskWriteBPS = append(series.DiskWriteBPS, diskW)
			series.NetRxBPS = append(series.NetRxBPS, netRx)
			series.NetRxMaxBPS = append(series.NetRxMaxBPS, netRxMax)
			series.NetTxBPS = append(series.NetTxBPS, netTx)
			series.NetTxMaxBPS = append(series.NetTxMaxBPS, netTxMax)
			series.TCPConns = append(series.TCPConns, tcpC)
			series.UDPConns = append(series.UDPConns, udpC)
			series.ProcessCount = append(series.ProcessCount, procC)
		}
		if rErr := rows.Err(); rErr != nil {
			return MetricsHistoryResponse{}, fmt.Errorf("iterate %s rows: %w", spec.MetricsTable, rErr)
		}
	}

	return MetricsHistoryResponse{
		MachineID:   machineID,
		Range:       spec.Range,
		StepSeconds: spec.MetricsStepSec,
		FromTS:      fromTS,
		ToTS:        toTS,
		Series:      series,
	}, nil
}

func (s *Service) verifyMachineVisible(ctx context.Context, machineID string, publicOnly bool) error {
	query := "SELECT 1 FROM machines WHERE id = ? AND deleting = 0"
	if publicOnly {
		query += " AND is_public = 1"
	}
	var one int
	err := s.store.Reader.QueryRowContext(ctx, query, machineID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMachineNotFound
	}
	if err != nil {
		return fmt.Errorf("check machine visibility: %w", err)
	}
	return nil
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

func writeErrorJSON(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{
		Error: errorBody{
			Code:    code,
			Message: message,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
