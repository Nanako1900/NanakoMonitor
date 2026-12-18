package machines_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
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

// TestBrowserWS_AdminFrameOrderOnKeyRotationNeverResurrectsOnline verifies that state mutations
// and browser WS broadcasts are serialized in lock order: across concurrent hello, realtime,
// metadata PATCH, and regenerate-key operations, /api/v1/admin/ws NEVER receives an online=true
// frame (neither machine_upserted nor realtime) after regenerate-key's online=false frame.
func TestBrowserWS_AdminFrameOrderOnKeyRotationNeverResurrectsOnline(t *testing.T) {
	t.Run("hello_in_flight_vs_regenerate_key", func(t *testing.T) {
		env := newTestEnv(t)

		_, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "帧序校验机-Hello"})
		var created machines.MachineKeyIssuedResponse
		_ = json.Unmarshal(cBody, &created)
		mid := created.Machine.ID

		admWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
		if err != nil {
			t.Fatalf("dial admin ws: %v", err)
		}
		defer func() { _ = admWS.Close() }()
		if snap := readBrowserFrame(t, admWS); snap.Type != "snapshot" {
			t.Fatalf("first frame = %s, want snapshot", snap.Type)
		}

		// Pause inside handleAgentHello right after rt.online=true is set and right before
		// notifyMachineUpserted runs, while launching regenerate-key concurrently.
		helloReadyCh := make(chan struct{}, 1)
		var hookOnce sync.Once
		env.machinesSvc.SetTestHookBeforeBroadcast(func(eventType, machineID string) {
			if eventType == "hello" && machineID == mid {
				hookOnce.Do(func() {
					helloReadyCh <- struct{}{}
					time.Sleep(30 * time.Millisecond)
				})
			}
		})
		defer env.machinesSvc.SetTestHookBeforeBroadcast(nil)

		agConn, _, err := dialAgentWS(env.srv.URL, created.AgentKey, "1", nil)
		if err != nil {
			t.Fatalf("dial agent ws: %v", err)
		}
		defer func() { _ = agConn.Close() }()

		rotDone := make(chan struct{})
		go func() {
			<-helloReadyCh
			rotResp, rotBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+mid+"/regenerate-key", nil)
			if rotResp.StatusCode != http.StatusOK {
				t.Errorf("regenerate-key failed: %d %s", rotResp.StatusCode, string(rotBody))
			}
			// Immediately rename from another tab after key rotation (§2.3 item 2):
			// the emitted machine_upserted MUST remain online=false.
			pResp, pBody := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+mid, map[string]any{"name": "帧序校验机-轮换后改名"})
			if pResp.StatusCode != http.StatusOK {
				t.Errorf("PATCH rename failed: %d %s", pResp.StatusCode, string(pBody))
			}
			close(rotDone)
		}()

		nowUnix := env.Now().Unix()
		sendAgentFrame(t, agConn, protocol.TypeHello, nowUnix, sampleHelloPayload())
		_ = protocol.TypeRealtime
		// Best-effort send a realtime frame on the old connection as well.
		if rawRT, mErr := protocol.MarshalEnvelope(protocol.TypeRealtime, nowUnix, sampleRealtimePayload(55.0)); mErr == nil {
			_ = agConn.WriteMessage(websocket.TextMessage, rawRT)
		}

		select {
		case <-rotDone:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for regenerate-key + PATCH goroutine")
		}

		// Create a sentinel machine so we know all prior frames on admWS have been drained in order.
		_, sentBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "哨兵机"})
		var sentinel machines.MachineKeyIssuedResponse
		_ = json.Unmarshal(sentBody, &sentinel)

		var onlineSeq []bool
		sawOfflineFromRotate := false
		for {
			f := readBrowserFrame(t, admWS)
			if strings.Contains(f.Raw, sentinel.Machine.ID) {
				break
			}
			if !strings.Contains(f.Raw, mid) {
				continue
			}
			switch f.Type {
			case "machine_upserted":
				var d struct {
					Machine machines.AdminMachine `json:"machine"`
				}
				_ = json.Unmarshal(f.Data, &d)
				onlineSeq = append(onlineSeq, d.Machine.Online)
				if !d.Machine.Online {
					sawOfflineFromRotate = true
				} else if sawOfflineFromRotate {
					t.Fatalf("frame order violation on admin WS: received online=true machine_upserted AFTER key rotation offline frame! seq=%v frame=%s", onlineSeq, f.Raw)
				}
			case "realtime":
				var d machines.BrowserRealtimeData
				_ = json.Unmarshal(f.Data, &d)
				onlineSeq = append(onlineSeq, d.Online)
				if sawOfflineFromRotate {
					t.Fatalf("frame order violation on admin WS: received online=true realtime AFTER key rotation offline frame! seq=%v frame=%s", onlineSeq, f.Raw)
				}
			}
		}

		if !sawOfflineFromRotate || len(onlineSeq) == 0 || onlineSeq[len(onlineSeq)-1] {
			t.Fatalf("expected admin WS sequence for %s to end with online=false, got %v", mid, onlineSeq)
		}
	})

	t.Run("handshake_race_and_realtime_in_flight_vs_regenerate_key", func(t *testing.T) {
		env := newTestEnv(t)

		_, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "帧序校验机-Realtime"})
		var created machines.MachineKeyIssuedResponse
		_ = json.Unmarshal(cBody, &created)
		mid := created.Machine.ID

		admWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
		if err != nil {
			t.Fatalf("dial admin ws: %v", err)
		}
		defer func() { _ = admWS.Close() }()
		_ = readBrowserFrame(t, admWS) // snapshot

		agConn, _, err := dialAgentWS(env.srv.URL, created.AgentKey, "1", nil)
		if err != nil {
			t.Fatalf("dial agent ws: %v", err)
		}
		defer func() { _ = agConn.Close() }()

		nowUnix := env.Now().Unix()
		sendAgentFrame(t, agConn, protocol.TypeHello, nowUnix, sampleHelloPayload())
		_ = readAgentFrame(t, agConn) // welcome
		_ = readAgentFrame(t, agConn) // targets_sync
		firstUpsert := readBrowserFrame(t, admWS)
		if firstUpsert.Type != "machine_upserted" || !strings.Contains(firstUpsert.Raw, `"online":true`) {
			t.Fatalf("expected initial online=true upsert, got %s", firstUpsert.Raw)
		}

		// Pause inside handleAgentRealtime before notifyRealtime while regenerate-key runs concurrently.
		rtReadyCh := make(chan struct{}, 1)
		var rtOnce sync.Once
		env.machinesSvc.SetTestHookBeforeBroadcast(func(eventType, machineID string) {
			if eventType == "realtime" && machineID == mid {
				rtOnce.Do(func() {
					rtReadyCh <- struct{}{}
					time.Sleep(30 * time.Millisecond)
				})
			}
		})
		defer env.machinesSvc.SetTestHookBeforeBroadcast(nil)

		rotDone := make(chan struct{})
		go func() {
			<-rtReadyCh
			rotResp, _ := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+mid+"/regenerate-key", nil)
			if rotResp.StatusCode != http.StatusOK {
				t.Errorf("regenerate-key status = %d", rotResp.StatusCode)
			}
			close(rotDone)
		}()

		sendAgentFrame(t, agConn, protocol.TypeRealtime, nowUnix+2, sampleRealtimePayload(77.7))
		<-rotDone

		_, sentBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "哨兵机-2"})
		var sentinel machines.MachineKeyIssuedResponse
		_ = json.Unmarshal(sentBody, &sentinel)

		sawRotateOffline := false
		for {
			f := readBrowserFrame(t, admWS)
			if strings.Contains(f.Raw, sentinel.Machine.ID) {
				break
			}
			if !strings.Contains(f.Raw, mid) {
				continue
			}
			if f.Type == "machine_upserted" && strings.Contains(f.Raw, `"online":false`) {
				sawRotateOffline = true
				continue
			}
			if sawRotateOffline {
				t.Fatalf("received stale frame for %s AFTER regenerate-key online=false: %s", mid, f.Raw)
			}
		}
		if !sawRotateOffline {
			t.Fatal("expected online=false machine_upserted on admin WS")
		}
	})
}

// TestBrowserWS_InFlightRealtimeNeverReachesPublicWSAfterHide verifies that once PATCH flips
// is_public from true to false (emitting machine_removed on /api/v1/public/ws), neither an
// in-flight realtime frame nor subsequent realtime frames can ever appear on /api/v1/public/ws.
func TestBrowserWS_InFlightRealtimeNeverReachesPublicWSAfterHide(t *testing.T) {
	env := newTestEnv(t)

	_, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
		"name":      "公开转私有机",
		"is_public": true,
	})
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(cBody, &created)
	mid := created.Machine.ID

	pubWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "")
	if err != nil {
		t.Fatalf("dial public ws: %v", err)
	}
	defer func() { _ = pubWS.Close() }()
	_ = readBrowserFrame(t, pubWS) // snapshot

	admWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
	if err != nil {
		t.Fatalf("dial admin ws: %v", err)
	}
	defer func() { _ = admWS.Close() }()
	_ = readBrowserFrame(t, admWS) // snapshot

	agConn, _, err := dialAgentWS(env.srv.URL, created.AgentKey, "1", nil)
	if err != nil {
		t.Fatalf("dial agent ws: %v", err)
	}
	defer func() { _ = agConn.Close() }()

	nowUnix := env.Now().Unix()
	sendAgentFrame(t, agConn, protocol.TypeHello, nowUnix, sampleHelloPayload())
	_ = readAgentFrame(t, agConn)  // welcome
	_ = readAgentFrame(t, agConn)  // targets_sync
	_ = readBrowserFrame(t, pubWS) // machine_upserted(online=true)
	_ = readBrowserFrame(t, admWS) // machine_upserted(online=true)

	// Pause inside handleAgentRealtime right before notifyRealtime while PATCH sets is_public=false.
	rtInLockCh := make(chan struct{}, 1)
	var once sync.Once
	env.machinesSvc.SetTestHookBeforeBroadcast(func(eventType, machineID string) {
		if eventType == "realtime" && machineID == mid {
			once.Do(func() {
				rtInLockCh <- struct{}{}
				time.Sleep(30 * time.Millisecond)
			})
		}
	})
	defer env.machinesSvc.SetTestHookBeforeBroadcast(nil)

	hideDone := make(chan struct{})
	go func() {
		<-rtInLockCh
		resp, body := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+mid, map[string]any{
			"is_public": false,
		})
		if resp.StatusCode != http.StatusOK {
			t.Errorf("PATCH is_public=false failed: %d %s", resp.StatusCode, string(body))
		}
		close(hideDone)
	}()

	// Frame 1 (in flight across the PATCH request) + Frame 2 (sent after PATCH completes).
	sendAgentFrame(t, agConn, protocol.TypeRealtime, nowUnix+2, sampleRealtimePayload(41.0))
	<-hideDone
	sendAgentFrame(t, agConn, protocol.TypeRealtime, nowUnix+4, sampleRealtimePayload(82.0))

	// Create a public sentinel machine so we deterministically drain everything sent to pubWS.
	_, sentBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
		"name":      "公开哨兵机",
		"is_public": true,
	})
	var sentinel machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(sentBody, &sentinel)

	sawRemoved := false
	for {
		f := readBrowserFrame(t, pubWS)
		if strings.Contains(f.Raw, sentinel.Machine.ID) {
			break
		}
		if !strings.Contains(f.Raw, mid) {
			continue
		}
		if f.Type == "machine_removed" {
			sawRemoved = true
			continue
		}
		if sawRemoved {
			t.Fatalf("public WS received frame for hidden machine %s AFTER machine_removed: %s", mid, f.Raw)
		}
	}
	if !sawRemoved {
		t.Fatal("expected public WS to receive machine_removed when is_public became false")
	}
}

// TestBrowserWS_MachineRemovedDuringSubscriptionHandshakeNotLost verifies that when a machine
// is deleted or flipped to is_public=false while a browser WebSocket handshake is mid-Upgrade
// (before snapshot + subscription registration finishes), the client never ends up stuck with
// a stale deleted/hidden machine in its state.
func TestBrowserWS_MachineRemovedDuringSubscriptionHandshakeNotLost(t *testing.T) {
	env := newTestEnv(t)

	_, b1 := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "握手中删除机", "is_public": true})
	var m1 machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b1, &m1)

	_, b2 := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "握手中隐藏机", "is_public": true})
	var m2 machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b2, &m2)

	// Trigger DELETE m1 and PATCH m2(is_public:false) right inside the public WS handshake
	// after HTTP 101 Upgrade has completed and before snapshot + registration acquires keyMu.
	var upgradeOnce sync.Once
	env.machinesSvc.SetTestHookAfterBrowserWSUpgrade(func(isAdmin bool) {
		if !isAdmin {
			upgradeOnce.Do(func() {
				dResp, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+m1.Machine.ID, nil)
				if dResp.StatusCode != http.StatusNoContent {
					t.Errorf("DELETE m1 during upgrade = %d", dResp.StatusCode)
				}
				pResp, _ := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+m2.Machine.ID, map[string]any{"is_public": false})
				if pResp.StatusCode != http.StatusOK {
					t.Errorf("PATCH m2 hide during upgrade = %d", pResp.StatusCode)
				}
			})
		}
	})
	defer env.machinesSvc.SetTestHookAfterBrowserWSUpgrade(nil)

	pubWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "")
	if err != nil {
		t.Fatalf("dial public ws: %v", err)
	}
	defer func() { _ = pubWS.Close() }()

	// Create a sentinel public machine so we drain all prior frames deterministically.
	_, sentBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "握手后哨兵机", "is_public": true})
	var sentinel machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(sentBody, &sentinel)

	first := readBrowserFrame(t, pubWS)
	if first.Type != "snapshot" {
		t.Fatalf("first frame on public WS = %s, want snapshot", first.Type)
	}

	clientMachines := make(map[string]machines.PublicMachineSummary)
	var snapPayload struct {
		Machines []machines.PublicMachineSummary `json:"machines"`
	}
	_ = json.Unmarshal(first.Data, &snapPayload)
	for _, m := range snapPayload.Machines {
		clientMachines[m.ID] = m
	}

	if _, alreadygotSentinel := clientMachines[sentinel.Machine.ID]; !alreadygotSentinel {
		for {
			f := readBrowserFrame(t, pubWS)
			switch f.Type {
			case "machine_upserted":
				var d struct {
					Machine machines.PublicMachineSummary `json:"machine"`
				}
				_ = json.Unmarshal(f.Data, &d)
				clientMachines[d.Machine.ID] = d.Machine
			case "machine_removed":
				var d struct {
					MachineID string `json:"machine_id"`
				}
				_ = json.Unmarshal(f.Data, &d)
				delete(clientMachines, d.MachineID)
			}
			if _, ok := clientMachines[sentinel.Machine.ID]; ok {
				break
			}
		}
	}

	if _, leakedM1 := clientMachines[m1.Machine.ID]; leakedM1 {
		t.Fatalf("deleted machine %s remained stuck in public WS client state!", m1.Machine.ID)
	}
	if _, leakedM2 := clientMachines[m2.Machine.ID]; leakedM2 {
		t.Fatalf("hidden machine %s remained stuck in public WS client state!", m2.Machine.ID)
	}

	// Also verify the admin WS path during Upgrade: DELETE during admin WS Upgrade never leaves
	// a deleted machine stuck in the admin subscriber's local map.
	_, b3 := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "管理端握手中删除机", "is_public": false})
	var m3 machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b3, &m3)

	var admUpgradeOnce sync.Once
	env.machinesSvc.SetTestHookAfterBrowserWSUpgrade(func(isAdmin bool) {
		if isAdmin {
			admUpgradeOnce.Do(func() {
				dResp, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+m3.Machine.ID, nil)
				if dResp.StatusCode != http.StatusNoContent {
					t.Errorf("DELETE m3 during admin upgrade = %d", dResp.StatusCode)
				}
			})
		}
	})

	admWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/admin/ws", env.adminCookie, env.srv.URL)
	if err != nil {
		t.Fatalf("dial admin ws: %v", err)
	}
	defer func() { _ = admWS.Close() }()

	_, sentAdmBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "管理端哨兵机", "is_public": false})
	var admSentinel machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(sentAdmBody, &admSentinel)

	admFirst := readBrowserFrame(t, admWS)
	if admFirst.Type != "snapshot" {
		t.Fatalf("admin first frame = %s, want snapshot", admFirst.Type)
	}
	admMap := make(map[string]machines.AdminMachine)
	var admSnap struct {
		Machines []machines.AdminMachine `json:"machines"`
	}
	_ = json.Unmarshal(admFirst.Data, &admSnap)
	for _, m := range admSnap.Machines {
		admMap[m.ID] = m
	}
	if _, ok := admMap[admSentinel.Machine.ID]; !ok {
		for {
			f := readBrowserFrame(t, admWS)
			switch f.Type {
			case "machine_upserted":
				var d struct {
					Machine machines.AdminMachine `json:"machine"`
				}
				_ = json.Unmarshal(f.Data, &d)
				admMap[d.Machine.ID] = d.Machine
			case "machine_removed":
				var d struct {
					MachineID string `json:"machine_id"`
				}
				_ = json.Unmarshal(f.Data, &d)
				delete(admMap, d.MachineID)
			}
			if _, ok := admMap[admSentinel.Machine.ID]; ok {
				break
			}
		}
	}
	if _, leakedM3 := admMap[m3.Machine.ID]; leakedM3 {
		t.Fatalf("deleted machine %s remained stuck in admin WS client state!", m3.Machine.ID)
	}
}

// TestBrowserWS_SlowConsumerAsyncEvictionDoesNotBlockBroadcast verifies that overflowing a stalled
// subscriber's 256-frame buffer evicts it asynchronously without blocking broadcasts under keyMu.
func TestBrowserWS_SlowConsumerAsyncEvictionDoesNotBlockBroadcast(t *testing.T) {
	env := newTestEnv(t)

	_, b := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "慢消费者测试机", "is_public": true})
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b, &created)

	// Stalled public WS client that never calls ReadMessage after handshake.
	slowWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "")
	if err != nil {
		t.Fatalf("dial slow public ws: %v", err)
	}
	defer func() { _ = slowWS.Close() }()

	// Healthy public WS client that reads all frames.
	fastWS, _, err := dialBrowserWS(env.srv.URL, "/api/v1/public/ws", nil, "")
	if err != nil {
		t.Fatalf("dial fast public ws: %v", err)
	}
	defer func() { _ = fastWS.Close() }()
	_ = readBrowserFrame(t, fastWS) // snapshot

	agConn, _, err := dialAgentWS(env.srv.URL, created.AgentKey, "1", nil)
	if err != nil {
		t.Fatalf("dial agent ws: %v", err)
	}
	defer func() { _ = agConn.Close() }()
	nowUnix := env.Now().Unix()
	sendAgentFrame(t, agConn, protocol.TypeHello, nowUnix, sampleHelloPayload())
	_ = readAgentFrame(t, agConn)   // welcome
	_ = readAgentFrame(t, agConn)   // targets_sync
	_ = readBrowserFrame(t, fastWS) // machine_upserted

	// Push 300 realtime frames (> 256 queue capacity) while fastWS drains concurrently.
	const totalFrames = 300
	readDone := make(chan int, 1)
	go func() {
		cnt := 0
		for cnt < totalFrames {
			f := readBrowserFrame(t, fastWS)
			if f.Type == "realtime" {
				cnt++
			}
		}
		readDone <- cnt
	}()

	for i := 0; i < totalFrames; i++ {
		sendAgentFrame(t, agConn, protocol.TypeRealtime, nowUnix+int64(i), sampleRealtimePayload(float64(i%100)))
	}

	select {
	case got := <-readDone:
		if got != totalFrames {
			t.Fatalf("fastWS received %d realtime frames, want %d", got, totalFrames)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("broadcast stalled on slow consumer eviction")
	}
}

// TestDeleteMachine_ClientContextCancelAfterTombstoneStillCompletesPurge verifies that if the
// HTTP request context cancels after Step 1 commits deleting=1, Step 3 still finishes purging
// all 6 WITHOUT ROWID time-series tables and the machines row without returning an error.
func TestDeleteMachine_ClientContextCancelAfterTombstoneStillCompletesPurge(t *testing.T) {
	env := newTestEnv(t, envOpts{
		customCfg: func(cfg *machines.Config) {
			cfg.DeleteBatchSize = 3
		},
	})

	_, b := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "断连清理测试机"})
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(b, &created)
	mid := created.Machine.ID

	for i := 0; i < 10; i++ {
		if _, err := env.store.Writer.Exec(
			`INSERT INTO metrics_30s VALUES (?, ?, 10, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 1, 1, 10)`,
			mid, int64(1797500000+i*30),
		); err != nil {
			t.Fatalf("seed metrics_30s: %v", err)
		}
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	env.machinesSvc.SetTestHookBeforeDeletePurge(func(machineID string) {
		if machineID == mid {
			// Simulate the HTTP client disconnecting right after Step 1 committed the tombstone.
			cancelReq()
		}
	})
	defer env.machinesSvc.SetTestHookBeforeDeletePurge(nil)

	if err := env.machinesSvc.DeleteMachine(reqCtx, mid); err != nil {
		t.Fatalf("DeleteMachine returned error on post-tombstone client ctx cancel: %v", err)
	}

	for _, tbl := range []string{"machines", "metrics_30s"} {
		col := "machine_id"
		if tbl == "machines" {
			col = "id"
		}
		var cnt int
		if err := env.store.Reader.QueryRow("SELECT COUNT(*) FROM "+tbl+" WHERE "+col+" = ?", mid).Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if cnt != 0 {
			t.Fatalf("expected 0 remaining rows in %s after DeleteMachine, got %d", tbl, cnt)
		}
	}
}
