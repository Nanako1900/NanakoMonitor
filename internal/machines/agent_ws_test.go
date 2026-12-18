package machines_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/agent"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

func wsURLFromHTTP(httpURL, path string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http") + path
}

func dialAgentWS(httpServerURL, agentKey, protoVer string, extraHeaders http.Header) (*websocket.Conn, *http.Response, error) {
	hdr := http.Header{}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			hdr.Add(k, v)
		}
	}
	if agentKey != "" {
		hdr.Set("Authorization", "Bearer "+agentKey)
	}
	if protoVer != "" {
		hdr.Set(protocol.HeaderProtocolVersion, protoVer)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	return dialer.Dial(wsURLFromHTTP(httpServerURL, protocol.AgentWSPath), hdr)
}

func sendAgentFrame(t *testing.T, conn *websocket.Conn, msgType string, ts int64, payload any) {
	t.Helper()
	raw, err := protocol.MarshalEnvelope(msgType, ts, payload)
	if err != nil {
		t.Fatalf("MarshalEnvelope(%s): %v", msgType, err)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatalf("WriteMessage(%s): %v", msgType, err)
	}
}

func readAgentFrame(t *testing.T, conn *websocket.Conn) protocol.Envelope {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	env, err := protocol.UnmarshalEnvelope(data)
	if err != nil {
		t.Fatalf("UnmarshalEnvelope: %v (%s)", err, string(data))
	}
	return env
}

func expectWSCloseCode(t *testing.T, conn *websocket.Conn, wantCode int) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var closeErr *websocket.CloseError
		if errors.As(err, &closeErr) && closeErr.Code == wantCode {
			return
		}
		t.Fatalf("expected WebSocket CloseError code %d, got err: %v", wantCode, err)
	}
}

func sampleHelloPayload() protocol.HelloPayload {
	return protocol.HelloPayload{
		AgentVersion: "v0.1.0",
		IPv4:         nil,
		IPv6:         nil,
		SystemInfo: protocol.SystemInfo{
			OSName:        "Debian GNU/Linux 12 (bookworm)",
			KernelVersion: "6.1.0-28-amd64",
			Arch:          "amd64",
			CPUModel:      "AMD EPYC 7763",
			CPUCores:      4,
			VirtType:      "kvm",
		},
	}
}

func sampleRealtimePayload(cpuPct float64) protocol.RealtimePayload {
	return protocol.RealtimePayload{
		CPUPct:         cpuPct,
		Load1:          1.25,
		Load5:          0.95,
		Load15:         0.75,
		MemUsedBytes:   1073741824,
		MemTotalBytes:  4294967296,
		SwapUsedBytes:  0,
		SwapTotalBytes: 1073741824,
		DiskUsedBytes:  10737418240,
		DiskTotalBytes: 42949672960,
		Disks: []protocol.DiskMountUsage{
			{Mountpoint: "/", FSType: "ext4", UsedBytes: 10737418240, TotalBytes: 42949672960},
		},
		DisksTruncated:  false,
		DiskReadBPS:     4096,
		DiskWriteBPS:    8192,
		NetRxBPS:        125000,
		NetTxBPS:        64000,
		NetRxTotalBytes: 987654321,
		NetTxTotalBytes: 123456789,
		TCPConns:        42,
		UDPConns:        7,
		ProcessCount:    118,
		UptimeSeconds:   86400,
	}
}

// TestAgentWS_AuthRejectionForWrongOldAndDeletedKeys verifies AC-13, AC-14, AC-15, and AC-46.
func TestAgentWS_AuthRejectionForWrongOldAndDeletedKeys(t *testing.T) {
	env := newTestEnv(t)

	// 1. Missing key and wrong key are rejected with HTTP 401 INVALID_AGENT_KEY, creating 0 machines (AC-15).
	wrongKey := "nm_WrongKey00000000000000000000000000000000000"
	for _, tc := range []struct {
		label string
		key   string
	}{
		{"missing bearer", ""},
		{"wrong key", wrongKey},
	} {
		conn, resp, err := dialAgentWS(env.srv.URL, tc.key, "1", nil)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("%s: expected handshake failure", tc.label)
		}
		if resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: status = %v, want 401", tc.label, resp)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(body), "INVALID_AGENT_KEY") {
			t.Fatalf("%s: body = %s, want INVALID_AGENT_KEY", tc.label, string(body))
		}
	}

	// Verify 0 machines were auto-created (AC-15) and wrongKey was not logged (AC-46).
	var machineCount int
	_ = env.store.Reader.QueryRow("SELECT COUNT(*) FROM machines").Scan(&machineCount)
	if machineCount != 0 {
		t.Fatalf("machines count after wrong key = %d, want 0", machineCount)
	}
	if strings.Contains(env.logBuf.String(), wrongKey) {
		t.Fatalf("wrongKey leaked into server logs: %s", env.logBuf.String())
	}

	// 2. Create a machine, check unsupported protocol version returns 426.
	cResp, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "东京-Agent-01"})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create machine: %d %s", cResp.StatusCode, string(cBody))
	}
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(cBody, &created)
	oldKey := created.AgentKey
	mid := created.Machine.ID

	_, verResp, verErr := dialAgentWS(env.srv.URL, oldKey, "2", nil)
	if verErr == nil || verResp == nil || verResp.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("protocol version 2: resp=%v err=%v, want 426", verResp, verErr)
	}
	_ = verResp.Body.Close()

	// Seed a historical metrics_30s row for this machine to verify AC-13 preserves historical data on key rotation.
	if _, err := env.store.Writer.Exec(
		`INSERT INTO metrics_30s VALUES (?, 1797500040, 22.5, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 1, 1, 10)`,
		mid,
	); err != nil {
		t.Fatalf("seed historical metrics_30s: %v", err)
	}

	// 3. Connect with oldKey, complete hello + realtime, confirm machine is online.
	conn1, _, err := dialAgentWS(env.srv.URL, oldKey, "1", nil)
	if err != nil {
		t.Fatalf("dial with valid oldKey: %v", err)
	}
	defer func() { _ = conn1.Close() }()

	nowUnix := env.Now().Unix()
	sendAgentFrame(t, conn1, protocol.TypeHello, nowUnix, sampleHelloPayload())
	if w := readAgentFrame(t, conn1); w.Type != protocol.TypeWelcome {
		t.Fatalf("frame 1 = %s, want welcome", w.Type)
	}
	if ts := readAgentFrame(t, conn1); ts.Type != protocol.TypeTargetsSync {
		t.Fatalf("frame 2 = %s, want targets_sync", ts.Type)
	}
	sendAgentFrame(t, conn1, protocol.TypeRealtime, nowUnix, sampleRealtimePayload(44.2))

	// Wait briefly for realtime frame processing and verify online = true.
	waitForMachineOnlineState(t, env, mid, true)

	// 4. Regenerate key (AC-13):
	//    - HTTP 200 response immediately shows machine.online = false & latest_metrics = null
	//    - conn1 is disconnected within < 1s with Close 4001 (key_revoked)
	//    - oldKey reconnection is rejected with HTTP 401 INVALID_AGENT_KEY
	//    - newKey connects as the SAME machine_id and historical metrics_30s row is preserved!
	rotResp, rotBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+mid+"/regenerate-key", nil)
	if rotResp.StatusCode != http.StatusOK {
		t.Fatalf("regenerate-key: %d %s", rotResp.StatusCode, string(rotBody))
	}
	var rotated machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(rotBody, &rotated)
	newKey := rotated.AgentKey
	if newKey == oldKey || rotated.Machine.Online || rotated.Machine.LatestMetrics != nil {
		t.Fatalf("regenerate-key must immediately mark machine offline and clear latest_metrics: %+v", rotated.Machine)
	}

	expectWSCloseCode(t, conn1, protocol.CloseKeyRevoked)

	// Reconnect attempt with revoked oldKey -> 401 INVALID_AGENT_KEY.
	_, oldReResp, oldReErr := dialAgentWS(env.srv.URL, oldKey, "1", nil)
	if oldReErr == nil || oldReResp == nil || oldReResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked oldKey reconnect: resp=%v err=%v, want 401", oldReResp, oldReErr)
	}
	_ = oldReResp.Body.Close()

	// Reconnect with newKey -> succeeds on same machine_id; historical metrics_30s row still exists!
	conn2, _, err := dialAgentWS(env.srv.URL, newKey, "1", nil)
	if err != nil {
		t.Fatalf("dial with newKey: %v", err)
	}
	defer func() { _ = conn2.Close() }()
	sendAgentFrame(t, conn2, protocol.TypeHello, nowUnix+5, sampleHelloPayload())
	welcomeEnv := readAgentFrame(t, conn2)
	var welcome protocol.WelcomePayload
	_ = welcomeEnv.DecodePayload(&welcome)
	if welcome.MachineID != mid {
		t.Fatalf("welcome.machine_id = %q, want %q", welcome.MachineID, mid)
	}
	_ = readAgentFrame(t, conn2) // targets_sync
	waitForMachineOnlineState(t, env, mid, true)

	var histCount int
	_ = env.store.Reader.QueryRow("SELECT COUNT(*) FROM metrics_30s WHERE machine_id = ?", mid).Scan(&histCount)
	if histCount != 1 {
		t.Fatalf("historical metrics_30s count after key rotation = %d, want 1", histCount)
	}

	// 5. Delete machine (AC-14, AC-15):
	//    - conn2 is immediately closed with Close 4002 (machine_deleted)
	//    - reconnecting with newKey (deleted machine's key) is rejected with HTTP 401 INVALID_AGENT_KEY!
	delResp, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+mid, nil)
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE machine = %d, want 204", delResp.StatusCode)
	}
	expectWSCloseCode(t, conn2, protocol.CloseMachineDeleted)

	_, delReResp, delReErr := dialAgentWS(env.srv.URL, newKey, "1", nil)
	if delReErr == nil || delReResp == nil || delReResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted machine key reconnect: resp=%v err=%v, want 401", delReResp, delReErr)
	}
	_ = delReResp.Body.Close()
}

// TestAgentWS_KeyRotationHandshakeRaceGuard deterministically reproduces and verifies the NNK-20 race:
// an old-key WebSocket handshake passes HTTP Bearer DB authentication BEFORE regenerate-key runs,
// then completes registration and sends hello AFTER regenerate-key has rotated the key and marked
// the machine offline. The connection must be closed with 4001 and must NOT mark the machine online.
func TestAgentWS_KeyRotationHandshakeRaceGuard(t *testing.T) {
	env := newTestEnv(t)

	cResp, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "竞态测试机"})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create machine: %d", cResp.StatusCode)
	}
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(cBody, &created)
	oldKey := created.AgentKey
	mid := created.Machine.ID

	authPassedCh := make(chan struct{})
	resumeHandshakeCh := make(chan struct{})
	var once sync.Once
	env.machinesSvc.SetTestHookAfterAgentKeyLookup(func(machineID string) {
		if machineID == mid {
			once.Do(func() {
				close(authPassedCh)
				<-resumeHandshakeCh
			})
		}
	})
	defer env.machinesSvc.SetTestHookAfterAgentKeyLookup(nil)

	type dialResult struct {
		conn *websocket.Conn
		err  error
	}
	dialDone := make(chan dialResult, 1)
	go func() {
		conn, _, err := dialAgentWS(env.srv.URL, oldKey, "1", nil)
		dialDone <- dialResult{conn: conn, err: err}
	}()

	// Wait until oldKey has already passed the SQLite key_hash check in HandleAgentWS.
	select {
	case <-authPassedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for oldKey handshake to reach post-auth hook")
	}

	// Rotate key while the oldKey handshake is mid-flight!
	rotResp, rotBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+mid+"/regenerate-key", nil)
	if rotResp.StatusCode != http.StatusOK {
		close(resumeHandshakeCh)
		t.Fatalf("regenerate-key failed: %d %s", rotResp.StatusCode, string(rotBody))
	}

	// Unblock the delayed oldKey handshake so it upgrades and tries to register & send hello.
	close(resumeHandshakeCh)

	res := <-dialDone
	if res.err == nil && res.conn != nil {
		defer func() { _ = res.conn.Close() }()
		// Attempt to send hello + realtime on the upgraded connection; server must reject with Close 4001.
		rawHello, _ := protocol.MarshalEnvelope(protocol.TypeHello, env.Now().Unix(), sampleHelloPayload())
		_ = res.conn.WriteMessage(websocket.TextMessage, rawHello)
		expectWSCloseCode(t, res.conn, protocol.CloseKeyRevoked)
	}

	// Verify machine remained strictly offline in both admin and public endpoints.
	_, admBody := env.adminJSONRequest(http.MethodGet, "/api/v1/admin/machines/"+mid, nil)
	var admDetail machines.AdminMachineDetailResponse
	_ = json.Unmarshal(admBody, &admDetail)
	if admDetail.Machine.Online || admDetail.Machine.LatestMetrics != nil {
		t.Fatalf("NNK-20 race regression: oldKey handshake flipped machine online! %+v", admDetail.Machine)
	}

	_, pubBody := env.publicGET("/api/v1/public/machines/" + mid)
	var pubDetail machines.PublicMachineDetailResponse
	_ = json.Unmarshal(pubBody, &pubDetail)
	if pubDetail.Machine.Online || pubDetail.Machine.LatestMetrics != nil {
		t.Fatalf("NNK-20 race regression on public API: %+v", pubDetail.Machine)
	}
}

// TestAgentWS_HelloRealtimeSanitizationBatchAckSupersededAndOfflineGrace verifies §1–§4, AC-21, AC-23, AC-25, and NNK-14 reminders.
func TestAgentWS_HelloRealtimeSanitizationBatchAckSupersededAndOfflineGrace(t *testing.T) {
	env := newTestEnv(t, envOpts{
		customCfg: func(cfg *machines.Config) {
			cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
			cfg.OfflineGracePeriod = 150 * time.Millisecond
			cfg.AgentPingInterval = 100 * time.Millisecond
			cfg.AgentReadTimeout = 2 * time.Second
		},
	})

	cResp, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "法兰克福-02"})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create machine: %d", cResp.StatusCode)
	}
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(cBody, &created)
	key := created.AgentKey
	mid := created.Machine.ID

	// Seed an enabled ping target so initial targets_sync carries it.
	nowUnix := env.Now().Unix()
	if _, err := env.store.Writer.Exec(
		`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
		 VALUES ('t-sync-1', '广州电信', 'tcp', '202.96.128.86', 443, 1, 0, 'all', 1, ?, ?)`,
		nowUnix, nowUnix,
	); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	// 1. Sending realtime before hello must be rejected with Close 1002.
	badConn, _, err := dialAgentWS(env.srv.URL, key, "1", nil)
	if err != nil {
		t.Fatalf("dial badConn: %v", err)
	}
	sendAgentFrame(t, badConn, protocol.TypeRealtime, nowUnix, sampleRealtimePayload(10))
	expectWSCloseCode(t, badConn, websocket.CloseProtocolError)
	_ = badConn.Close()

	// 2. Connect via X-Forwarded-For with dirty hello strings & arch="riscv64" + 70 mountpoints in realtime.
	xff := http.Header{}
	xff.Set("X-Forwarded-For", "198.51.100.44")
	conn1, _, err := dialAgentWS(env.srv.URL, key, "1", xff)
	if err != nil {
		t.Fatalf("dial conn1: %v", err)
	}
	defer func() { _ = conn1.Close() }()

	v6 := "2001:db8::44"
	dirtyHello := protocol.HelloPayload{
		AgentVersion: "v0.1.0\u202e\x00",
		IPv4:         nil, // must be filled from X-Forwarded-For 198.51.100.44
		IPv6:         &v6,
		SystemInfo: protocol.SystemInfo{
			OSName:        "Ubuntu 24.04\x07\u202e",
			KernelVersion: "6.8.0-generic",
			Arch:          "riscv64",
			CPUModel:      "RISC-V Core",
			CPUCores:      0, // sanitized to 1
			VirtType:      "kvm!@#",
		},
	}
	sendAgentFrame(t, conn1, protocol.TypeHello, nowUnix, dirtyHello)

	welcomeFrame := readAgentFrame(t, conn1)
	if welcomeFrame.Type != protocol.TypeWelcome {
		t.Fatalf("expected welcome, got %s", welcomeFrame.Type)
	}
	syncFrame := readAgentFrame(t, conn1)
	if syncFrame.Type != protocol.TypeTargetsSync {
		t.Fatalf("expected targets_sync, got %s", syncFrame.Type)
	}
	var syncPayload protocol.TargetsSyncPayload
	_ = syncFrame.DecodePayload(&syncPayload)
	if len(syncPayload.Targets) != 1 || syncPayload.Targets[0].TargetID != "t-sync-1" || syncPayload.Targets[0].Port == nil || *syncPayload.Targets[0].Port != 443 {
		t.Fatalf("unexpected targets_sync payload: %+v", syncPayload)
	}

	// Build realtime payload with 70 mountpoints (root "/" placed last to verify deterministic "/" first + top 63 truncation).
	rt70 := sampleRealtimePayload(62.5)
	rt70.Disks = make([]protocol.DiskMountUsage, 0, 70)
	for i := 1; i <= 69; i++ {
		rt70.Disks = append(rt70.Disks, protocol.DiskMountUsage{
			Mountpoint: fmt.Sprintf("/mnt/disk-%02d", i),
			FSType:     "xfs",
			UsedBytes:  int64(i * 100),
			TotalBytes: int64(i * 1000),
		})
	}
	rt70.Disks = append(rt70.Disks, protocol.DiskMountUsage{
		Mountpoint: "/",
		FSType:     "ext4",
		UsedBytes:  500,
		TotalBytes: 2000,
	})
	sendAgentFrame(t, conn1, protocol.TypeRealtime, nowUnix, rt70)

	// Send an unknown message type (§2: must be ignored without disconnecting), then metrics_batch & ping_batch (NNK-14 reminder: must receive ack).
	sendAgentFrame(t, conn1, "unknown_future_type", nowUnix, map[string]any{"foo": "bar"})
	sendAgentFrame(t, conn1, protocol.TypeMetricsBatch, nowUnix, protocol.MetricsBatchPayload{
		BatchID: "m-test-001",
		Points: []protocol.MetricsPoint{
			{BucketTS: 1797500040, CPUPct: 50.0, MemUsedBytes: 100, MemTotalBytes: 200},
		},
	})
	ack1 := readAgentFrame(t, conn1)
	if ack1.Type != protocol.TypeAck {
		t.Fatalf("expected ack for metrics_batch, got %s", ack1.Type)
	}
	var ackPayload1 protocol.AckPayload
	_ = ack1.DecodePayload(&ackPayload1)
	if ackPayload1.BatchID != "m-test-001" || ackPayload1.AcceptedCount != 0 {
		t.Fatalf("unexpected metrics_batch ack: %+v", ackPayload1)
	}

	sendAgentFrame(t, conn1, protocol.TypePingBatch, nowUnix, protocol.PingBatchPayload{
		BatchID: "p-test-001",
		Records: []protocol.PingRecord{
			{TargetID: "t-sync-1", BucketTS: 1797500040, SentCount: 60, LossCount: 60, LossRate: 100.0},
		},
	})
	ack2 := readAgentFrame(t, conn1)
	var ackPayload2 protocol.AckPayload
	_ = ack2.DecodePayload(&ackPayload2)
	if ack2.Type != protocol.TypeAck || ackPayload2.BatchID != "p-test-001" {
		t.Fatalf("unexpected ping_batch ack: %s %+v", ack2.Type, ackPayload2)
	}

	// Verify admin GET reflects sanitized hello, IPv4 fallback + reported IPv6, arch="riscv64", and 64-item truncated disks with "/" first.
	_, admBody := env.adminJSONRequest(http.MethodGet, "/api/v1/admin/machines/"+mid, nil)
	var admDetail machines.AdminMachineDetailResponse
	_ = json.Unmarshal(admBody, &admDetail)
	m := admDetail.Machine
	if !m.Online || m.IPv4 == nil || *m.IPv4 != "198.51.100.44" || m.IPv6 == nil || *m.IPv6 != "2001:db8::44" {
		t.Fatalf("unexpected admin machine online/IPs: %+v", m)
	}
	if m.AgentVersion == nil || *m.AgentVersion != "v0.1.0" || m.SystemInfo == nil || m.SystemInfo.Arch != "riscv64" || m.SystemInfo.CPUCores != 1 || m.SystemInfo.VirtType != "kvm" {
		t.Fatalf("unexpected sanitized hello fields: ver=%v sys=%+v", m.AgentVersion, m.SystemInfo)
	}
	if m.LatestMetrics == nil || !m.LatestMetrics.DisksTruncated || len(m.LatestMetrics.Disks) != 64 || m.LatestMetrics.Disks[0].Mountpoint != "/" {
		t.Fatalf("expected 64 truncated disks with '/' at index 0, got %+v", m.LatestMetrics)
	}

	// 3. Supersede conn1 with conn2 -> conn1 receives Close 4000 (superseded), machine stays online!
	conn2, _, err := dialAgentWS(env.srv.URL, key, "1", xff)
	if err != nil {
		t.Fatalf("dial conn2: %v", err)
	}
	expectWSCloseCode(t, conn1, protocol.CloseSuperseded)

	sendAgentFrame(t, conn2, protocol.TypeHello, nowUnix, dirtyHello)
	_ = readAgentFrame(t, conn2) // welcome
	_ = readAgentFrame(t, conn2) // targets_sync
	sendAgentFrame(t, conn2, protocol.TypeRealtime, nowUnix, sampleRealtimePayload(21.0))

	// 4. Close conn2 normally: machine transitions to online=false, latest_metrics=null after OfflineGracePeriod (150ms), keeping last_seen_at!
	_ = conn2.Close()
	waitForMachineOnlineState(t, env, mid, false)

	_, afterBody := env.publicGET("/api/v1/public/machines/" + mid)
	var afterPub machines.PublicMachineDetailResponse
	_ = json.Unmarshal(afterBody, &afterPub)
	if afterPub.Machine.Online || afterPub.Machine.LatestMetrics != nil || afterPub.Machine.LastSeenAt == nil {
		t.Fatalf("expected offline with latest_metrics=null and preserved last_seen_at, got %+v", afterPub.Machine)
	}
}

// TestRealAgentClientEndToEndWithPanel connects the real NNK-14 internal/agent.Agent implementation
// to the panel server and verifies live hello + realtime reporting and key-rotation revocation.
func TestRealAgentClientEndToEndWithPanel(t *testing.T) {
	env := newTestEnv(t)

	cResp, cBody := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
		"name": "真实Agent联调机",
	})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create machine: %d %s", cResp.StatusCode, string(cBody))
	}
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(cBody, &created)
	mid := created.Machine.ID

	agentCfg, err := agent.LoadConfig(agent.LoadOptions{
		ServerURLOverride:  env.srv.URL,
		InsecureHTTPFlag:   true,
		SkipDefaultEnvFile: true,
		LookupEnv: func(k string) (string, bool) {
			if k == "NANAKO_AGENT_KEY" {
				return created.AgentKey, true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("agent.LoadConfig: %v", err)
	}

	syncCh := make(chan protocol.TargetsSyncPayload, 4)
	realAgent := agent.New(agentCfg, nil, nil, agent.Options{
		RealtimeInterval: 60 * time.Millisecond,
		OnTargetsSync: func(p protocol.TargetsSyncPayload) {
			select {
			case syncCh <- p:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- realAgent.Run(ctx)
	}()
	defer func() {
		cancel()
		<-agentDone
	}()

	// Wait for targets_sync confirmation on the real agent and online + latest_metrics on the panel!
	select {
	case <-syncCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for real agent to receive targets_sync from panel")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		_, pubBody := env.publicGET("/api/v1/public/machines/" + mid)
		var detail machines.PublicMachineDetailResponse
		_ = json.Unmarshal(pubBody, &detail)
		if detail.Machine.Online && detail.Machine.SystemInfo != nil && detail.Machine.LatestMetrics != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("real agent did not populate online+system_info+latest_metrics in time: %+v", detail.Machine)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Rotate key while real agent is running -> panel immediately marks offline and rejects old key.
	rotResp, _ := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines/"+mid+"/regenerate-key", nil)
	if rotResp.StatusCode != http.StatusOK {
		t.Fatalf("regenerate-key: %d", rotResp.StatusCode)
	}
	waitForMachineOnlineState(t, env, mid, false)
}

func waitForMachineOnlineState(t *testing.T, env *testEnv, machineID string, wantOnline bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, b := env.adminJSONRequest(http.MethodGet, "/api/v1/admin/machines/"+machineID, nil)
		var detail machines.AdminMachineDetailResponse
		if err := json.Unmarshal(b, &detail); err == nil && detail.Machine.Online == wantOnline {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for machine %s online=%v (last=%s)", machineID, wantOnline, string(b))
		}
		time.Sleep(15 * time.Millisecond)
	}
}
