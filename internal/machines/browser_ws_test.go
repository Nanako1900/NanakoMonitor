package machines_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

type rawBrowserFrame struct {
	Type string          `json:"type"`
	TS   string          `json:"ts"`
	Data json.RawMessage `json:"data"`
	Raw  string          `json:"-"`
}

func dialBrowserWS(httpServerURL, path string, cookie *http.Cookie, origin string) (*websocket.Conn, *http.Response, error) {
	hdr := http.Header{}
	if cookie != nil {
		hdr.Set("Cookie", cookie.Name+"="+cookie.Value)
	}
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	return dialer.Dial(wsURLFromHTTP(httpServerURL, path), hdr)
}

func readBrowserFrame(t *testing.T, conn *websocket.Conn) rawBrowserFrame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("readBrowserFrame: %v", err)
	}
	var f rawBrowserFrame
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("unmarshal browser frame: %v (%s)", err, string(data))
	}
	f.Raw = string(data)
	return f
}

// TestBrowserWS_PublicAndAdminSnapshotEventsAndAC40Isolation verifies browser-ws-protocol.md §1–§2,
// AC-13, AC-14, AC-20, AC-21, AC-23, AC-25, AC-39, AC-40, AC-41, and NNK-10/NNK-20 requirements.
func TestBrowserWS_PublicAndAdminSnapshotEventsAndAC40Isolation(t *testing.T) {
	env := newTestEnv(t, envOpts{
		customCfg: func(cfg *machines.Config) {
			cfg.OfflineGracePeriod = 2 * time.Second
		},
	})

	// 1. Plain HTTP GET without Upgrade returns 400 WEBSOCKET_UPGRADE_REQUIRED.
	pubPlainResp, pubPlainBody := env.publicGET("/api/v1/public/ws")
	if pubPlainResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(pubPlainBody), "WEBSOCKET_UPGRADE_REQUIRED") {
		t.Fatalf("plain GET /api/v1/public/ws = %d %s, want 400 WEBSOCKET_UPGRADE_REQUIRED", pubPlainResp.StatusCode, string(pubPlainBody))
	}

	admPlainReq, _ := http.NewRequest(http.MethodGet, env.srv.URL+"/api/v1/admin/ws", nil)
	admPlainReq.AddCookie(env.adminCookie)
	admPlainReq.Header.Set("Origin", env.srv.URL)
	admPlainResp, err := http.DefaultClient.Do(admPlainReq)
	if err != nil {
		t.Fatalf("plain GET /api/v1/admin/ws: %v", err)
	}
	admPlainBody, _ := io.ReadAll(admPlainResp.Body)
	_ = admPlainResp.Body.Close()
	if admPlainResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(admPlainBody), "WEBSOCKET_UPGRADE_REQUIRED") {
		t.Fatalf("plain GET /api/v1/admin/ws = %d %s, want 400 WEBSOCKET_UPGRADE_REQUIRED", admPlainResp.StatusCode, string(admPlainBody))
	}

	// 2. Unauthenticated /api/v1/admin/ws -> 401 UNAUTHORIZED; foreign Origin with valid cookie -> 403 ORIGIN_MISMATCH.
	_, unauthResp, unauthErr := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", nil, "https://evil.example.com")
	if unauthErr == nil || unauthResp == nil || unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin ws = %v %v, want 401", unauthResp, unauthErr)
	}
	_ = unauthResp.Body.Close()

	_, evilAdmResp, evilAdmErr := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, "https://evil.example.com")
	if evilAdmErr == nil || evilAdmResp == nil || evilAdmResp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign Origin admin ws = %v %v, want 403", evilAdmResp, evilAdmErr)
	}
	evilAdmBody, _ := io.ReadAll(evilAdmResp.Body)
	_ = evilAdmResp.Body.Close()
	if !strings.Contains(string(evilAdmBody), "ORIGIN_MISMATCH") {
		t.Fatalf("foreign Origin admin ws body = %s, want ORIGIN_MISMATCH", string(evilAdmBody))
	}

	_, evilPubResp, evilPubErr := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "https://evil.example.com")
	if evilPubErr == nil || evilPubResp == nil || evilPubResp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign Origin public ws = %v %v, want 403", evilPubResp, evilPubErr)
	}
	_ = evilPubResp.Body.Close()

	// 3. Seed one public machine M1 and one private machine M2 before connecting WS clients.
	_, b1 := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "公开东京-01", "is_public": true})
	var m1 machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b1, &m1)

	_, b2 := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "内部数据库机", "is_public": false})
	var m2 machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b2, &m2)

	var allPublicFrames []string
	recordPub := func(f rawBrowserFrame) rawBrowserFrame {
		allPublicFrames = append(allPublicFrames, f.Raw)
		return f
	}

	// 4. Connect public WS and admin WS; verify first frame is snapshot.
	pubWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "")
	if err != nil {
		t.Fatalf("dial public ws: %v", err)
	}
	defer func() { _ = pubWS.Close() }()

	admWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
	if err != nil {
		t.Fatalf("dial admin ws: %v", err)
	}
	defer func() { _ = admWS.Close() }()

	pubSnap := recordPub(readBrowserFrame(t, pubWS))
	if pubSnap.Type != "snapshot" {
		t.Fatalf("public first frame = %s, want snapshot", pubSnap.Type)
	}
	var pubSnapData struct {
		Machines []machines.PublicMachineSummary `json:"machines"`
	}
	_ = json.Unmarshal(pubSnap.Data, &pubSnapData)
	if len(pubSnapData.Machines) != 1 || pubSnapData.Machines[0].ID != m1.Machine.ID {
		t.Fatalf("public snapshot machines = %+v, want only M1", pubSnapData.Machines)
	}

	admSnap := readBrowserFrame(t, admWS)
	if admSnap.Type != "snapshot" {
		t.Fatalf("admin first frame = %s, want snapshot", admSnap.Type)
	}
	var admSnapData struct {
		Machines []machines.AdminMachine `json:"machines"`
	}
	_ = json.Unmarshal(admSnap.Data, &admSnapData)
	if len(admSnapData.Machines) != 2 {
		t.Fatalf("admin snapshot machines len = %d, want 2", len(admSnapData.Machines))
	}

	// 5. Connect Agent for PRIVATE M2 first -> Admin WS gets machine_upserted + realtime; Public WS gets NOTHING!
	v4Priv := "203.0.113.200"
	v6Priv := "2001:db8::200"
	privHello := sampleHelloPayload()
	privHello.IPv4 = &v4Priv
	privHello.IPv6 = &v6Priv

	agPriv, _, err := dialAgentWS(env.srv.URL, m2.AgentKey, "1", nil)
	if err != nil {
		t.Fatalf("dial private agent: %v", err)
	}
	defer func() { _ = agPriv.Close() }()
	nowUnix := env.Now().Unix()
	sendAgentFrame(t, agPriv, protocol.TypeHello, nowUnix, privHello)
	_ = readAgentFrame(t, agPriv) // welcome
	_ = readAgentFrame(t, agPriv) // targets_sync
	sendAgentFrame(t, agPriv, protocol.TypeRealtime, nowUnix, sampleRealtimePayload(88.8))

	admPrivUpsert := readBrowserFrame(t, admWS)
	admPrivRT := readBrowserFrame(t, admWS)
	if admPrivUpsert.Type != "machine_upserted" || admPrivRT.Type != "realtime" {
		t.Fatalf("admin ws expected machine_upserted then realtime for private M2, got %s, %s", admPrivUpsert.Type, admPrivRT.Type)
	}

	// 6. Connect Agent for PUBLIC M1 -> BOTH Public WS and Admin WS receive machine_upserted(online=true) + realtime.
	v4Pub := "203.0.113.101"
	v6Pub := "2001:db8::101"
	pubHello := sampleHelloPayload()
	pubHello.IPv4 = &v4Pub
	pubHello.IPv6 = &v6Pub

	agPub1, _, err := dialAgentWS(env.srv.URL, m1.AgentKey, "1", nil)
	if err != nil {
		t.Fatalf("dial public agent 1: %v", err)
	}
	sendAgentFrame(t, agPub1, protocol.TypeHello, nowUnix, pubHello)
	_ = readAgentFrame(t, agPub1) // welcome
	_ = readAgentFrame(t, agPub1) // targets_sync
	sendAgentFrame(t, agPub1, protocol.TypeRealtime, nowUnix, sampleRealtimePayload(33.3))

	pubUpsert1 := recordPub(readBrowserFrame(t, pubWS))
	pubRT1 := recordPub(readBrowserFrame(t, pubWS))
	if pubUpsert1.Type != "machine_upserted" || pubRT1.Type != "realtime" {
		t.Fatalf("public ws expected M1 machine_upserted + realtime (with zero M2 frames!), got %s, %s", pubUpsert1.Type, pubRT1.Type)
	}
	_ = readBrowserFrame(t, admWS) // M1 machine_upserted
	_ = readBrowserFrame(t, admWS) // M1 realtime

	// 7. Rapid reconnect of M1 within 30s grace window (§2.3 item 3 & NNK-20: new hello MUST always push online=true machine_upserted).
	_ = agPub1.Close()
	agPub2, _, err := dialAgentWS(env.srv.URL, m1.AgentKey, "1", nil)
	if err != nil {
		t.Fatalf("dial public agent 2: %v", err)
	}
	defer func() { _ = agPub2.Close() }()
	sendAgentFrame(t, agPub2, protocol.TypeHello, nowUnix+1, pubHello)
	_ = readAgentFrame(t, agPub2) // welcome
	_ = readAgentFrame(t, agPub2) // targets_sync

	pubUpsertReconnect := recordPub(readBrowserFrame(t, pubWS))
	if pubUpsertReconnect.Type != "machine_upserted" || !strings.Contains(pubUpsertReconnect.Raw, `"online":true`) {
		t.Fatalf("expected immediate online:true machine_upserted on rapid reconnect within 30s, got %s", pubUpsertReconnect.Raw)
	}
	_ = readBrowserFrame(t, admWS) // M1 reconnect machine_upserted

	// 8. Regenerate key on M1 -> immediately pushes online:false, latest_metrics:null machine_upserted without waiting 30s (AC-13).
	rotResp, rotBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+m1.Machine.ID+"/regenerate-key", nil)
	if rotResp.StatusCode != http.StatusOK {
		t.Fatalf("regenerate-key: %d %s", rotResp.StatusCode, string(rotBody))
	}
	var m1Rot machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(rotBody, &m1Rot)

	pubUpsertOffline := recordPub(readBrowserFrame(t, pubWS))
	if pubUpsertOffline.Type != "machine_upserted" || !strings.Contains(pubUpsertOffline.Raw, `"online":false`) || !strings.Contains(pubUpsertOffline.Raw, `"latest_metrics":null`) {
		t.Fatalf("expected immediate online:false machine_upserted on regenerate-key, got %s", pubUpsertOffline.Raw)
	}
	admUpsertOffline := readBrowserFrame(t, admWS)
	if admUpsertOffline.Type != "machine_upserted" || !strings.Contains(admUpsertOffline.Raw, `"online":false`) {
		t.Fatalf("expected admin online:false machine_upserted on regenerate-key, got %s", admUpsertOffline.Raw)
	}

	// 9. PATCH M1 is_public: false -> Public WS receives machine_removed; Admin WS receives machine_upserted (AC-41).
	hideResp, _ := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+m1.Machine.ID, map[string]any{"is_public": false})
	if hideResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH M1 hide: %d", hideResp.StatusCode)
	}
	pubRemovedOnHide := recordPub(readBrowserFrame(t, pubWS))
	if pubRemovedOnHide.Type != "machine_removed" || !strings.Contains(pubRemovedOnHide.Raw, m1.Machine.ID) {
		t.Fatalf("expected public machine_removed when is_public->false, got %s", pubRemovedOnHide.Raw)
	}
	admHideUpsert := readBrowserFrame(t, admWS)
	if admHideUpsert.Type != "machine_upserted" || !strings.Contains(admHideUpsert.Raw, `"is_public":false`) {
		t.Fatalf("expected admin machine_upserted(is_public:false), got %s", admHideUpsert.Raw)
	}

	// Re-publish M1 is_public: true -> Public WS receives machine_upserted; then DELETE M2 (private) & DELETE M1 (public).
	showResp, _ := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+m1.Machine.ID, map[string]any{"is_public": true})
	if showResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH M1 show: %d", showResp.StatusCode)
	}
	pubShow := recordPub(readBrowserFrame(t, pubWS))
	if pubShow.Type != "machine_upserted" {
		t.Fatalf("expected public machine_upserted when is_public->true, got %s", pubShow.Raw)
	}
	_ = readBrowserFrame(t, admWS)

	// Delete private M2 -> ONLY Admin WS receives machine_removed; Public WS must NOT receive private M2's ID!
	delM2, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+m2.Machine.ID, nil)
	if delM2.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE M2: %d", delM2.StatusCode)
	}
	admDelM2 := readBrowserFrame(t, admWS)
	if admDelM2.Type != "machine_removed" || !strings.Contains(admDelM2.Raw, m2.Machine.ID) {
		t.Fatalf("expected admin machine_removed for M2, got %s", admDelM2.Raw)
	}

	// Delete public M1 -> BOTH Public WS and Admin WS receive machine_removed for M1!
	delM1, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+m1.Machine.ID, nil)
	if delM1.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE M1: %d", delM1.StatusCode)
	}
	pubDelM1 := recordPub(readBrowserFrame(t, pubWS))
	if pubDelM1.Type != "machine_removed" || !strings.Contains(pubDelM1.Raw, m1.Machine.ID) {
		t.Fatalf("expected public machine_removed for M1 (and zero M2 leak), got %s", pubDelM1.Raw)
	}
	admDelM1 := readBrowserFrame(t, admWS)
	if admDelM1.Type != "machine_removed" || !strings.Contains(admDelM1.Raw, m1.Machine.ID) {
		t.Fatalf("expected admin machine_removed for M1, got %s", admDelM1.Raw)
	}

	// 10. AC-40 exhaustive scan across ALL raw frames ever emitted on /api/v1/public/ws!
	forbiddenOnPublicWS := []string{
		"203.0.113.101",
		"2001:db8::101",
		"203.0.113.200",
		"2001:db8::200",
		"ipv4",
		"ipv6",
		"hostname",
		"agent_version",
		"key_hash",
		"upgrade_command",
		m1.AgentKey,
		m1Rot.AgentKey,
		m2.AgentKey,
		m2.Machine.ID,
		"内部数据库机",
	}
	for idx, rawFrame := range allPublicFrames {
		for _, secret := range forbiddenOnPublicWS {
			if strings.Contains(rawFrame, secret) {
				t.Fatalf("AC-40 violation on public WS frame #%d: leaked %q in %s", idx, secret, rawFrame)
			}
		}
	}
}

// TestAdminWS_SessionRevocationAndExpirationClosesWith4401 verifies AC-5, AC-6, and AC-7 on /api/v1/admin/ws.
func TestAdminWS_SessionRevocationAndExpirationClosesWith4401(t *testing.T) {
	env := newTestEnv(t, envOpts{
		customCfg: func(cfg *machines.Config) {
			cfg.BrowserPingInterval = 40 * time.Millisecond
		},
	})

	// 1. AC-6: Logout immediately closes active /api/v1/admin/ws with Close 4401 ("session_expired") within < 1s.
	admWS1, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
	if err != nil {
		t.Fatalf("dial admin ws 1: %v", err)
	}
	defer func() { _ = admWS1.Close() }()
	_ = readBrowserFrame(t, admWS1) // initial snapshot

	start := time.Now()
	logoutResp, logoutBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/session/logout", nil)
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST logout = %d %s, want 204", logoutResp.StatusCode, string(logoutBody))
	}
	expectWSCloseCode(t, admWS1, machines.CloseAdminSessionExpired)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("logout admin ws 4401 close took %v, want < 1s", elapsed)
	}

	// 2. AC-7: Expiring a session in SQLite closes active /api/v1/admin/ws with Close 4401 on heartbeat.
	rawToken2 := "s_admin_expiring_session_token_abcdef01234567"
	sum2 := sha256.Sum256([]byte(rawToken2))
	hash2 := hex.EncodeToString(sum2[:])
	nowUnix := env.Now().Unix()
	if _, err := env.store.Writer.Exec(
		`INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, 'admin-1', 'nanako', '', ?, ?)`,
		hash2, nowUnix, nowUnix+3600,
	); err != nil {
		t.Fatalf("insert session 2: %v", err)
	}
	cookie2 := &http.Cookie{Name: auth.SessionCookieName, Value: rawToken2}

	admWS2, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", cookie2, env.srv.URL)
	if err != nil {
		t.Fatalf("dial admin ws 2: %v", err)
	}
	defer func() { _ = admWS2.Close() }()
	_ = readBrowserFrame(t, admWS2) // snapshot

	if _, err := env.store.Writer.Exec(`UPDATE sessions SET expires_at = ? WHERE token_hash = ?`, nowUnix-1, hash2); err != nil {
		t.Fatalf("expire session 2 in DB: %v", err)
	}
	expectWSCloseCode(t, admWS2, machines.CloseAdminSessionExpired)
}
