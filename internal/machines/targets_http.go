package machines

import (
	"errors"
	"log/slog"
	"net/http"
)

// HandleListPingTargets handles GET /api/v1/admin/ping-targets.
func (s *Service) HandleListPingTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := queryAdminPingTargets(r.Context(), s.store.Reader, "1 = 1")
	if err != nil {
		s.writeTargetError(w, r, "读取 Ping 目标失败", err)
		return
	}
	writeJSON(w, http.StatusOK, AdminPingTargetListResponse{Targets: targets})
}

// HandleCreatePingTarget handles POST /api/v1/admin/ping-targets.
func (s *Service) HandleCreatePingTarget(w http.ResponseWriter, r *http.Request) {
	var req pingTargetRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeValidationError(w, err)
		return
	}
	target, err := s.createPingTarget(r.Context(), req)
	if err != nil {
		s.writeTargetError(w, r, "创建 Ping 目标失败", err)
		return
	}
	writeJSON(w, http.StatusCreated, target)
}

// HandleUpdatePingTarget handles PATCH /api/v1/admin/ping-targets/{target_id}.
func (s *Service) HandleUpdatePingTarget(w http.ResponseWriter, r *http.Request) {
	var req pingTargetRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeValidationError(w, err)
		return
	}
	target, err := s.updatePingTarget(r.Context(), r.PathValue("target_id"), req)
	if err != nil {
		s.writeTargetError(w, r, "更新 Ping 目标失败", err)
		return
	}
	writeJSON(w, http.StatusOK, target)
}

// HandleDeletePingTarget handles DELETE /api/v1/admin/ping-targets/{target_id}.
func (s *Service) HandleDeletePingTarget(w http.ResponseWriter, r *http.Request) {
	if err := s.deletePingTarget(r.Context(), r.PathValue("target_id")); err != nil {
		s.writeTargetError(w, r, "删除 Ping 目标失败", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) writeTargetError(w http.ResponseWriter, r *http.Request, message string, err error) {
	var valErr *ValidationError
	switch {
	case errors.As(err, &valErr):
		writeValidationError(w, valErr)
	case errors.Is(err, ErrTargetNotFound):
		writeErrorJSON(w, http.StatusNotFound, "TARGET_NOT_FOUND", "Ping 目标不存在", nil)
	default:
		s.logger.ErrorContext(r.Context(), "ping target request failed",
			slog.String("method", r.Method),
			slog.String("target_id", r.PathValue("target_id")),
			slog.Any("error", err),
		)
		writeErrorJSON(w, http.StatusInternalServerError, "INTERNAL_ERROR", message, nil)
	}
}
