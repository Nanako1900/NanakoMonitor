package machines

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
)

const maxJSONBodyBytes = 64 << 10

// RegisterPublicRoutes registers public machine HTTP endpoints (and WS endpoints when enabled)
// onto the outer ServeMux via server.WithPublicRoutes.
// Never register /api/v1/admin/* endpoints here.
func (s *Service) RegisterPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/public/machines", s.HandleListPublicMachines)
	mux.HandleFunc("GET /api/v1/public/machines/{machine_id}", s.HandleGetPublicMachine)
	mux.HandleFunc("GET /api/v1/public/ws", s.HandlePublicWS)
	mux.HandleFunc("GET /api/v1/agent/ws", s.HandleAgentWS)
}

// RegisterAdminRoutes registers authenticated /api/v1/admin/* machine, Ping target and WS endpoints
// onto the RequireAdmin-protected adminMux via server.WithAdminRoutes.
func (s *Service) RegisterAdminRoutes(adminMux *http.ServeMux, _ *auth.Service) {
	adminMux.HandleFunc("GET /api/v1/admin/machines", s.HandleListAdminMachines)
	adminMux.HandleFunc("POST /api/v1/admin/machines", s.HandleCreateMachine)
	adminMux.HandleFunc("PUT /api/v1/admin/machine-order", s.HandleReorderMachines)
	adminMux.HandleFunc("GET /api/v1/admin/machines/{machine_id}", s.HandleGetAdminMachine)
	adminMux.HandleFunc("PATCH /api/v1/admin/machines/{machine_id}", s.HandleUpdateMachine)
	adminMux.HandleFunc("DELETE /api/v1/admin/machines/{machine_id}", s.HandleDeleteMachine)
	adminMux.HandleFunc("POST /api/v1/admin/machines/{machine_id}/regenerate-key", s.HandleRegenerateMachineKey)
	adminMux.HandleFunc("GET /api/v1/admin/ping-targets", s.HandleListPingTargets)
	adminMux.HandleFunc("POST /api/v1/admin/ping-targets", s.HandleCreatePingTarget)
	adminMux.HandleFunc("PATCH /api/v1/admin/ping-targets/{target_id}", s.HandleUpdatePingTarget)
	adminMux.HandleFunc("DELETE /api/v1/admin/ping-targets/{target_id}", s.HandleDeletePingTarget)
	adminMux.HandleFunc("GET /api/v1/admin/ws", s.HandleAdminWS)
}

// HandleListPublicMachines handles GET /api/v1/public/machines.
func (s *Service) HandleListPublicMachines(w http.ResponseWriter, r *http.Request) {
	resp, err := s.ListPublicMachines(r.Context())
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list public machines failed", slog.Any("error", err))
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "读取机器列表失败", nil)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// HandleGetPublicMachine handles GET /api/v1/public/machines/{machine_id}.
func (s *Service) HandleGetPublicMachine(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machine_id")
	if machineID == "" || len(machineID) > 64 {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}

	resp, err := s.GetPublicMachine(r.Context(), machineID)
	if errors.Is(err, ErrMachineNotFound) {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get public machine failed",
			slog.String("machine_id", machineID),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "读取机器详情失败", nil)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// HandleListAdminMachines handles GET /api/v1/admin/machines.
func (s *Service) HandleListAdminMachines(w http.ResponseWriter, r *http.Request) {
	resp, err := s.ListAdminMachines(r.Context())
	if err != nil {
		s.logger.ErrorContext(r.Context(), "list admin machines failed", slog.Any("error", err))
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "读取机器列表失败", nil)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type createMachineRequest struct {
	Name      optionalField[string] `json:"name"`
	IsPublic  optionalField[bool]   `json:"is_public"`
	SortOrder optionalField[int]    `json:"sort_order"`
}

// HandleCreateMachine handles POST /api/v1/admin/machines.
func (s *Service) HandleCreateMachine(w http.ResponseWriter, r *http.Request) {
	var req createMachineRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeValidationError(w, err)
		return
	}
	if !req.Name.Set || req.Name.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "机器名称长度必须在 1 到 50 个字符之间", map[string]any{"field": "name"})
		return
	}
	if req.IsPublic.Set && req.IsPublic.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "is_public 必须为布尔值", map[string]any{"field": "is_public"})
		return
	}
	if req.SortOrder.Set && req.SortOrder.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "sort_order 必须为整数", map[string]any{"field": "sort_order"})
		return
	}

	isPublic := true
	if req.IsPublic.Set {
		isPublic = req.IsPublic.Val
	}
	var sortOrder *int
	if req.SortOrder.Set {
		v := req.SortOrder.Val
		sortOrder = &v
	}

	resp, err := s.CreateMachine(r.Context(), CreateMachineParams{
		Name:      req.Name.Val,
		IsPublic:  isPublic,
		SortOrder: sortOrder,
	})
	if err != nil {
		var valErr *ValidationError
		if errors.As(err, &valErr) {
			writeValidationError(w, valErr)
			return
		}
		s.logger.ErrorContext(r.Context(), "create machine failed", slog.Any("error", err))
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "创建机器失败", nil)
		return
	}

	writeJSON(w, http.StatusCreated, resp)
}

// HandleGetAdminMachine handles GET /api/v1/admin/machines/{machine_id}.
func (s *Service) HandleGetAdminMachine(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machine_id")
	if machineID == "" || len(machineID) > 64 {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}

	resp, err := s.GetAdminMachine(r.Context(), machineID)
	if errors.Is(err, ErrMachineNotFound) {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "get admin machine failed",
			slog.String("machine_id", machineID),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "读取机器详情失败", nil)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type updateMachineRequest struct {
	Name      optionalField[string] `json:"name"`
	IsPublic  optionalField[bool]   `json:"is_public"`
	SortOrder optionalField[int]    `json:"sort_order"`
}

// HandleUpdateMachine handles PATCH /api/v1/admin/machines/{machine_id}.
func (s *Service) HandleUpdateMachine(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machine_id")
	if machineID == "" || len(machineID) > 64 {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}

	var req updateMachineRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeValidationError(w, err)
		return
	}
	if req.Name.Set && req.Name.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "机器名称长度必须在 1 到 50 个字符之间", map[string]any{"field": "name"})
		return
	}
	if req.IsPublic.Set && req.IsPublic.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "is_public 必须为布尔值", map[string]any{"field": "is_public"})
		return
	}
	if req.SortOrder.Set && req.SortOrder.Null {
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "sort_order 必须为整数", map[string]any{"field": "sort_order"})
		return
	}

	var params UpdateMachineParams
	if req.Name.Set {
		v := req.Name.Val
		params.Name = &v
	}
	if req.IsPublic.Set {
		v := req.IsPublic.Val
		params.IsPublic = &v
	}
	if req.SortOrder.Set {
		v := req.SortOrder.Val
		params.SortOrder = &v
	}

	updated, err := s.UpdateMachine(r.Context(), machineID, params)
	if err != nil {
		var valErr *ValidationError
		if errors.As(err, &valErr) {
			writeValidationError(w, valErr)
			return
		}
		if errors.Is(err, ErrMachineNotFound) {
			writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
			return
		}
		s.logger.ErrorContext(r.Context(), "update machine failed",
			slog.String("machine_id", machineID),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "更新机器失败", nil)
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

type reorderMachinesRequest struct {
	MachineIDs []string `json:"machine_ids"`
}

// HandleReorderMachines handles PUT /api/v1/admin/machine-order.
func (s *Service) HandleReorderMachines(w http.ResponseWriter, r *http.Request) {
	var req reorderMachinesRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeValidationError(w, err)
		return
	}

	resp, err := s.ReorderMachines(r.Context(), req.MachineIDs)
	if err != nil {
		var valErr *ValidationError
		if errors.As(err, &valErr) {
			writeValidationError(w, valErr)
			return
		}
		s.logger.ErrorContext(r.Context(), "reorder machines failed", slog.Any("error", err))
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "更新机器顺序失败", nil)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// HandleRegenerateMachineKey handles POST /api/v1/admin/machines/{machine_id}/regenerate-key.
func (s *Service) HandleRegenerateMachineKey(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machine_id")
	if machineID == "" || len(machineID) > 64 {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}

	resp, err := s.RegenerateKey(r.Context(), machineID)
	if errors.Is(err, ErrMachineNotFound) {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "regenerate machine key failed",
			slog.String("machine_id", machineID),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "重新生成密钥失败", nil)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// HandleDeleteMachine handles DELETE /api/v1/admin/machines/{machine_id}.
func (s *Service) HandleDeleteMachine(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machine_id")
	if machineID == "" || len(machineID) > 64 {
		writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
		return
	}

	if err := s.DeleteMachine(r.Context(), machineID); err != nil {
		if errors.Is(err, ErrMachineNotFound) {
			writeErrorJSON(w, http.StatusNotFound, "MACHINE_NOT_FOUND", "机器不存在", nil)
			return
		}
		s.logger.ErrorContext(r.Context(), "delete machine failed",
			slog.String("machine_id", machineID),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", "删除机器失败", nil)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return &ValidationError{Message: "请求体不能为空"}
	}
	body := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer func() { _ = body.Close() }()

	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return &ValidationError{Message: "请求 JSON 格式不合法"}
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &ValidationError{Message: "请求 JSON 格式不合法"}
	}
	return nil
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

func writeValidationError(w http.ResponseWriter, err error) {
	var valErr *ValidationError
	if errors.As(err, &valErr) {
		var details map[string]any
		if valErr.Field != "" {
			details = map[string]any{"field": valErr.Field}
		}
		writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", valErr.Message, details)
		return
	}
	writeErrorJSON(w, http.StatusBadRequest, "VALIDATION_ERROR", "请求参数校验失败", nil)
}

func writeErrorJSON(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	writeJSON(w, status, errorResponse{
		Error: errorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
