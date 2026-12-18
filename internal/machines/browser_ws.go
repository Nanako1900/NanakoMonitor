package machines

import (
	"net/http"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

type browserClient struct{}

func (s *Service) closeAllBrowserClients() {}

func (s *Service) notifyMachineUpserted(_ AdminMachine) {}

func (s *Service) notifyAdminMachineUpserted(_ AdminMachine) {}

func (s *Service) notifyPublicMachineRemoved(_ string) {}

func (s *Service) notifyMachineRemoved(_ string, _ bool) {}

func (s *Service) notifyRealtime(_ string, _ bool, _ string, _ protocol.RealtimeMetrics) {}

// HandlePublicWS handles GET /api/v1/public/ws (implemented in browser_ws commit).
func (s *Service) HandlePublicWS(w http.ResponseWriter, _ *http.Request) {
	writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
}

// HandleAdminWS handles GET /api/v1/admin/ws (implemented in browser_ws commit).
func (s *Service) HandleAdminWS(w http.ResponseWriter, _ *http.Request) {
	writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
}
