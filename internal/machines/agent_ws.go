package machines

import (
	"net/http"
)

type agentConn struct{}

func (c *agentConn) closeWithCode(_ int, _ string) {}

// HandleAgentWS handles GET /api/v1/agent/ws (implemented in agent_ws commit).
func (s *Service) HandleAgentWS(w http.ResponseWriter, _ *http.Request) {
	writeErrorJSON(w, http.StatusBadRequest, "WEBSOCKET_UPGRADE_REQUIRED", "该端点需要 WebSocket Upgrade 握手", nil)
}
