package machines_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/config"
	"github.com/Nanako1900/NanakoMonitor/internal/db"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
)

type testEnv struct {
	t           *testing.T
	dataDir     string
	store       *db.Store
	authSvc     *auth.Service
	machinesSvc *machines.Service
	srv         *httptest.Server
	adminCookie *http.Cookie
	logBuf      *syncBuffer
	clockMu     sync.Mutex
	now         time.Time
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type envOpts struct {
	adminSubsCSV        string
	omitAdminSubs       bool
	customCfg           func(*machines.Config)
	existingDataDir     string
	panelVersion        string
	agentReleaseVersion string
}

func newTestEnv(t *testing.T, opts ...envOpts) *testEnv {
	t.Helper()
	var o envOpts
	if len(opts) > 0 {
		o = opts[0]
	}

	dataDir := o.existingDataDir
	if dataDir == "" {
		dataDir = t.TempDir()
	}

	adminSubsCSV := "admin-1,42"
	if o.omitAdminSubs {
		adminSubsCSV = o.adminSubsCSV
	} else if o.adminSubsCSV != "" {
		adminSubsCSV = o.adminSubsCSV
	}

	panelVer := o.panelVersion
	if panelVer == "" {
		panelVer = "v0.1.0"
	}
	relVer := o.agentReleaseVersion
	if relVer == "" {
		relVer = panelVer
	}

	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	unstarted := httptest.NewUnstartedServer(nil)
	publicURL := "http://" + unstarted.Listener.Addr().String()

	store, err := db.Open(context.Background(), dataDir)
	if err != nil {
		_ = unstarted.Listener.Close()
		t.Fatalf("db.Open: %v", err)
	}

	env := &testEnv{
		t:       t,
		dataDir: dataDir,
		store:   store,
		logBuf:  logBuf,
		now:     time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC),
	}

	var adminSubs []string
	if strings.TrimSpace(adminSubsCSV) != "" {
		for _, p := range strings.Split(adminSubsCSV, ",") {
			if s := strings.TrimSpace(p); s != "" {
				adminSubs = append(adminSubs, s)
			}
		}
	}

	authCfg := auth.Config{
		PublicURL:    publicURL,
		OAuthBaseURL: config.OfficialNanakoAPIBaseURL,
		AdminSubs:    adminSubs,
		PanelVersion: panelVer,
	}
	if len(adminSubs) > 0 {
		authCfg.ClientID = "test_client_id"
		authCfg.ClientSecret = "test_client_secret"
	}

	authSvc, err := auth.NewService(authCfg, store, logger, auth.WithClock(env.Now))
	if err != nil {
		_ = store.Close()
		_ = unstarted.Listener.Close()
		t.Fatalf("auth.NewService: %v", err)
	}
	env.authSvc = authSvc

	mCfg := machines.Config{
		PublicURL:           publicURL,
		PanelVersion:        panelVer,
		AgentReleaseVersion: relVer,
		SessionValidator:    authSvc.IsSessionValid,
		Now:                 env.Now,
	}
	if o.customCfg != nil {
		o.customCfg(&mCfg)
	}

	machinesSvc, err := machines.NewService(mCfg, store, logger)
	if err != nil {
		_ = store.Close()
		_ = unstarted.Listener.Close()
		t.Fatalf("machines.NewService: %v", err)
	}
	if err := machinesSvc.ResumePendingDeletions(context.Background()); err != nil {
		_ = store.Close()
		_ = unstarted.Listener.Close()
		t.Fatalf("ResumePendingDeletions: %v", err)
	}
	authSvc.SetOnSessionRevoked(machinesSvc.CloseAdminWSBySession)
	env.machinesSvc = machinesSvc

	if len(adminSubs) > 0 {
		rawToken := "s_admin_test_session_token_0123456789abcdef"
		sum := sha256.Sum256([]byte(rawToken))
		tokenHash := hex.EncodeToString(sum[:])
		nowUnix := env.Now().UTC().Unix()
		if _, err := store.Writer.Exec(
			`INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			tokenHash, adminSubs[0], "nanako", "", nowUnix, nowUnix+auth.SessionTTLSeconds,
		); err != nil {
			t.Fatalf("seed admin session: %v", err)
		}
		env.adminCookie = &http.Cookie{
			Name:  auth.SessionCookieName,
			Value: rawToken,
		}
	}

	unstarted.Config.Handler = server.NewHandler(
		store,
		nil,
		logger,
		server.WithAuth(authSvc),
		server.WithPublicRoutes(machinesSvc.RegisterPublicRoutes),
		server.WithAdminRoutes(machinesSvc.RegisterAdminRoutes),
	)
	unstarted.Start()
	env.srv = unstarted

	t.Cleanup(func() {
		env.Close()
	})
	return env
}

func (e *testEnv) Now() time.Time {
	e.clockMu.Lock()
	defer e.clockMu.Unlock()
	return e.now
}

func (e *testEnv) AdvanceClock(d time.Duration) {
	e.clockMu.Lock()
	e.now = e.now.Add(d)
	e.clockMu.Unlock()
}

func (e *testEnv) Close() {
	if e.machinesSvc != nil {
		e.machinesSvc.Close()
		e.machinesSvc = nil
	}
	if e.srv != nil {
		e.srv.Close()
		e.srv = nil
	}
	if e.store != nil {
		_ = e.store.Close()
		e.store = nil
	}
}

func (e *testEnv) adminJSONRequest(method, path string, body any) (*http.Response, []byte) {
	e.t.Helper()
	var bodyReader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			bodyReader = strings.NewReader(v)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				e.t.Fatalf("marshal body: %v", err)
			}
			bodyReader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, bodyReader)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if e.adminCookie != nil {
		req.AddCookie(e.adminCookie)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", e.srv.URL)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	respBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, respBytes
}

func (e *testEnv) publicGET(path string) (*http.Response, []byte) {
	e.t.Helper()
	resp, err := http.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatalf("GET %s: %v", path, err)
	}
	respBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, respBytes
}

// TestMachineCreateValidationAndOneTimeKeyStorage verifies AC-10 and AC-12.
func TestMachineCreateValidationAndOneTimeKeyStorage(t *testing.T) {
	env := newTestEnv(t)

	// 1. Empty, whitespace-only, >50 Unicode chars, null name, or unknown field -> 400 VALIDATION_ERROR.
	invalidPayloads := []string{
		`{}`,
		`{"name": null}`,
		`{"name": ""}`,
		`{"name": "   \t  "}`,
		`{"name": "` + strings.Repeat("机", 51) + `"}`,
		`{"name": "东京-01", "extra": 123}`,
		`{"name": "东京-01"}{"trailing": true}`,
	}
	for _, payload := range invalidPayloads {
		resp, body := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", payload)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("payload %s status = %d (%s), want 400", payload, resp.StatusCode, string(body))
		}
		var errResp struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &errResp); err != nil || errResp.Error.Code != "VALIDATION_ERROR" {
			t.Fatalf("payload %s body = %s, want VALIDATION_ERROR", payload, string(body))
		}
	}

	// 2. Valid 50-character Unicode name (trimmed) succeeds with 201 Created (AC-10).
	name50 := strings.Repeat("东", 50)
	resp, body := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
		"name": "  " + name50 + "  ",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/admin/machines status = %d (%s), want 201", resp.StatusCode, string(body))
	}

	var issued machines.MachineKeyIssuedResponse
	if err := json.Unmarshal(body, &issued); err != nil {
		t.Fatalf("decode MachineKeyIssuedResponse: %v", err)
	}
	if issued.Machine.Name != name50 {
		t.Fatalf("machine.name = %q, want %q", issued.Machine.Name, name50)
	}
	if !issued.Machine.IsPublic {
		t.Fatal("default is_public must be true (AC-11)")
	}
	if issued.Machine.SortOrder != 1 || issued.Machine.Online {
		t.Fatalf("unexpected initial machine state: %+v", issued.Machine)
	}
	if !strings.HasPrefix(issued.AgentKey, "nm_") || len(issued.AgentKey) != 46 {
		t.Fatalf("agent_key = %q (len %d), want nm_ + 43 base64url chars (len 46)", issued.AgentKey, len(issued.AgentKey))
	}

	wantInstall := "curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/install.sh | sh -s -- --server " + env.srv.URL + " --key " + issued.AgentKey + " --version v0.1.0"
	if issued.InstallCommand != wantInstall {
		t.Fatalf("install_command = %q, want %q", issued.InstallCommand, wantInstall)
	}
	wantUpgrade := "curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/install.sh | sh -s -- --version v0.1.0"
	if issued.Machine.UpgradeCommand != wantUpgrade {
		t.Fatalf("upgrade_command = %q, want %q", issued.Machine.UpgradeCommand, wantUpgrade)
	}

	// 3. AC-12: SQLite stores ONLY SHA-256 hex (64 chars); plaintext key never appears in DB, logs, or subsequent GETs.
	var storedHash string
	if err := env.store.Reader.QueryRow("SELECT key_hash FROM machines WHERE id = ?", issued.Machine.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query key_hash: %v", err)
	}
	wantHash := machines.HashAgentKey(issued.AgentKey)
	if len(storedHash) != 64 || storedHash != wantHash {
		t.Fatalf("stored key_hash = %q, want 64-char sha256 %q", storedHash, wantHash)
	}

	// Scan raw SQLite file + WAL bytes and logs for plaintext key.
	for _, dbFile := range []string{env.store.DBPath, env.store.DBPath + "-wal"} {
		if rawBytes, err := os.ReadFile(dbFile); err == nil {
			if bytes.Contains(rawBytes, []byte(issued.AgentKey)) {
				t.Fatalf("plaintext agent_key leaked into %s!", dbFile)
			}
		}
	}
	if strings.Contains(env.logBuf.String(), issued.AgentKey) {
		t.Fatalf("plaintext agent_key leaked into logs: %s", env.logBuf.String())
	}

	// Subsequent admin and public GET responses must contain neither raw key nor key_hash.
	for _, check := range []struct {
		admin bool
		path  string
	}{
		{true, "/api/v1/admin/machines"},
		{true, "/api/v1/admin/machines/" + issued.Machine.ID},
		{false, "/api/v1/public/machines"},
		{false, "/api/v1/public/machines/" + issued.Machine.ID},
	} {
		var b []byte
		if check.admin {
			var r *http.Response
			r, b = env.adminJSONRequest(http.MethodGet, check.path, nil)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d", check.path, r.StatusCode)
			}
		} else {
			var r *http.Response
			r, b = env.publicGET(check.path)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d", check.path, r.StatusCode)
			}
		}
		s := string(b)
		if strings.Contains(s, issued.AgentKey) || strings.Contains(s, storedHash) {
			t.Fatalf("GET %s leaked key or key_hash: %s", check.path, s)
		}
	}
}

// TestMachinePatchReorderVisibilityAndPingTargetFiltering verifies AC-20, AC-39, AC-40, AC-41.
func TestMachinePatchReorderVisibilityAndPingTargetFiltering(t *testing.T) {
	env := newTestEnv(t)

	// Create 3 machines: M1 (public), M2 (private), M3 (public).
	create := func(name string, isPublic bool) machines.MachineKeyIssuedResponse {
		resp, body := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
			"name":      name,
			"is_public": isPublic,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create %s failed: %d %s", name, resp.StatusCode, string(body))
		}
		var out machines.MachineKeyIssuedResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	m1 := create("东京-01", true)
	env.AdvanceClock(time.Second)
	m2 := create("内网备份机", false)
	env.AdvanceClock(time.Second)
	m3 := create("法兰克福-01", true)

	// Populate IPv4/IPv6/agent_version/system_info on M1 and M2 in DB to test AC-40 isolation.
	if _, err := env.store.Writer.Exec(
		`UPDATE machines SET agent_version = 'v0.1.0', ipv4 = '203.0.113.10', ipv6 = '2001:db8::10',
		 os_name = 'Debian 12', kernel_version = '6.1.0', arch = 'riscv64', cpu_model = 'SiFive', cpu_cores = 4, virt_type = 'kvm'
		 WHERE id = ?`,
		m1.Machine.ID,
	); err != nil {
		t.Fatalf("seed m1 metadata: %v", err)
	}

	// Seed ping_targets: T1 (enabled, all), T2 (disabled, all), T3 (enabled, selected=[M1]), T4 (enabled, selected=[M2]), T5 (deleting=1, all).
	nowUnix := env.Now().Unix()
	targetsSQL := []struct {
		id, name, typ, addr string
		port                any
		enabled, deleting   int
		scope               string
		order               int
	}{
		{"t-1", "北京电信", "icmp", "106.37.71.253", nil, 1, 0, "all", 2},
		{"t-2", "已停用目标", "icmp", "123.125.81.6", nil, 0, 0, "all", 1},
		{"t-3", "上海TCP", "tcp", "202.96.209.133", 53, 1, 0, "selected", 1},
		{"t-4", "仅内网机目标", "icmp", "211.136.112.200", nil, 1, 0, "selected", 3},
		{"t-5", "删除中目标", "icmp", "202.96.128.86", nil, 1, 1, "all", 0},
	}
	for _, tg := range targetsSQL {
		if _, err := env.store.Writer.Exec(
			`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tg.id, tg.name, tg.typ, tg.addr, tg.port, tg.enabled, tg.deleting, tg.scope, tg.order, nowUnix, nowUnix,
		); err != nil {
			t.Fatalf("insert target %s: %v", tg.id, err)
		}
	}
	if _, err := env.store.Writer.Exec(`INSERT INTO ping_target_machines (target_id, machine_id) VALUES ('t-3', ?), ('t-4', ?)`, m1.Machine.ID, m2.Machine.ID); err != nil {
		t.Fatalf("insert ping_target_machines: %v", err)
	}

	// 1. Public list contains ONLY M1 and M3 (no M2, no IPs, no target addresses, arch="riscv64" preserved verbatim).
	pubResp, pubBody := env.publicGET("/api/v1/public/machines")
	if pubResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/public/machines = %d %s", pubResp.StatusCode, string(pubBody))
	}
	for _, forbidden := range []string{"203.0.113.10", "2001:db8::10", m2.Machine.ID, "内网备份机", "ipv4", "ipv6", "agent_version"} {
		if strings.Contains(string(pubBody), forbidden) {
			t.Fatalf("public machines list leaked %q: %s", forbidden, string(pubBody))
		}
	}
	var pubList machines.PublicMachineListResponse
	if err := json.Unmarshal(pubBody, &pubList); err != nil {
		t.Fatalf("decode PublicMachineListResponse: %v", err)
	}
	if len(pubList.Machines) != 2 || pubList.Machines[0].ID != m1.Machine.ID || pubList.Machines[1].ID != m3.Machine.ID {
		t.Fatalf("unexpected public machines: %+v", pubList.Machines)
	}
	if pubList.Machines[0].SystemInfo == nil || pubList.Machines[0].SystemInfo.Arch != "riscv64" {
		t.Fatalf("expected non-enum arch riscv64 preserved verbatim, got %+v", pubList.Machines[0].SystemInfo)
	}

	// 2. Public detail for private M2 returns 404 MACHINE_NOT_FOUND (indistinguishable from unknown ID, AC-40/AC-41).
	privDetailResp, privDetailBody := env.publicGET("/api/v1/public/machines/" + m2.Machine.ID)
	if privDetailResp.StatusCode != http.StatusNotFound || strings.Contains(string(privDetailBody), "内网备份机") {
		t.Fatalf("GET public detail for private machine = %d %s, want 404", privDetailResp.StatusCode, string(privDetailBody))
	}

	// 3. Public detail for M1 returns effective targets [t-3, t-1] in sort_order ASC without target addresses/ports (AC-40).
	m1PubResp, m1PubBody := env.publicGET("/api/v1/public/machines/" + m1.Machine.ID)
	if m1PubResp.StatusCode != http.StatusOK {
		t.Fatalf("GET public detail M1 = %d %s", m1PubResp.StatusCode, string(m1PubBody))
	}
	for _, forbiddenAddr := range []string{"106.37.71.253", "202.96.209.133", "203.0.113.10", "address", "port"} {
		if strings.Contains(string(m1PubBody), forbiddenAddr) {
			t.Fatalf("public machine detail leaked %q: %s", forbiddenAddr, string(m1PubBody))
		}
	}
	var m1PubDetail machines.PublicMachineDetailResponse
	if err := json.Unmarshal(m1PubBody, &m1PubDetail); err != nil {
		t.Fatalf("decode PublicMachineDetailResponse: %v", err)
	}
	if len(m1PubDetail.PingTargets) != 2 || m1PubDetail.PingTargets[0].ID != "t-3" || m1PubDetail.PingTargets[1].ID != "t-1" {
		t.Fatalf("unexpected M1 effective public targets: %+v", m1PubDetail.PingTargets)
	}

	// 4. Admin detail for private M2 returns 200 with full target configuration [t-1, t-4].
	m2AdmResp, m2AdmBody := env.adminJSONRequest(http.MethodGet, "/api/v1/admin/machines/"+m2.Machine.ID, nil)
	if m2AdmResp.StatusCode != http.StatusOK {
		t.Fatalf("GET admin detail M2 = %d %s", m2AdmResp.StatusCode, string(m2AdmBody))
	}
	var m2AdmDetail machines.AdminMachineDetailResponse
	if err := json.Unmarshal(m2AdmBody, &m2AdmDetail); err != nil {
		t.Fatalf("decode AdminMachineDetailResponse: %v", err)
	}
	if len(m2AdmDetail.PingTargets) != 2 || m2AdmDetail.PingTargets[0].ID != "t-1" || m2AdmDetail.PingTargets[1].ID != "t-4" {
		t.Fatalf("unexpected M2 effective admin targets: %+v", m2AdmDetail.PingTargets)
	}
	if len(m2AdmDetail.PingTargets[1].MachineIDs) != 1 || m2AdmDetail.PingTargets[1].MachineIDs[0] != m2.Machine.ID {
		t.Fatalf("expected t-4 machine_ids=[%s], got %+v", m2.Machine.ID, m2AdmDetail.PingTargets[1].MachineIDs)
	}

	// 5. Reorder validation: missing machine, duplicate ID, unknown ID -> 400 VALIDATION_ERROR.
	for _, badOrder := range [][]string{
		{m1.Machine.ID, m2.Machine.ID},                                   // missing M3
		{m1.Machine.ID, m1.Machine.ID, m3.Machine.ID},                    // duplicate M1
		{m1.Machine.ID, m2.Machine.ID, m3.Machine.ID, "unknown-machine"}, // unknown ID
	} {
		r, b := env.adminJSONRequest(http.MethodPut, "/api/v1/admin/machine-order", map[string]any{
			"machine_ids": badOrder,
		})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad reorder %v status = %d (%s), want 400", badOrder, r.StatusCode, string(b))
		}
	}

	// Valid reorder: [M3, M2, M1] -> sort_order 1, 2, 3; public list now returns [M3, M1] (AC-20).
	reResp, reBody := env.adminJSONRequest(http.MethodPut, "/api/v1/admin/machine-order", map[string]any{
		"machine_ids": []string{m3.Machine.ID, m2.Machine.ID, m1.Machine.ID},
	})
	if reResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/admin/machine-order = %d %s", reResp.StatusCode, string(reBody))
	}

	// PATCH M3 name & toggle M1 is_public = false (AC-20, AC-41).
	patchResp, patchBody := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+m3.Machine.ID, map[string]any{
		"name": "法兰克福-主力",
	})
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH M3 = %d %s", patchResp.StatusCode, string(patchBody))
	}
	hideResp, hideBody := env.adminJSONRequest(http.MethodPatch, "/api/v1/admin/machines/"+m1.Machine.ID, map[string]any{
		"is_public": false,
	})
	if hideResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH M1 hide = %d %s", hideResp.StatusCode, string(hideBody))
	}

	_, pubBodyAfter := env.publicGET("/api/v1/public/machines")
	var pubListAfter machines.PublicMachineListResponse
	if err := json.Unmarshal(pubBodyAfter, &pubListAfter); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(pubListAfter.Machines) != 1 || pubListAfter.Machines[0].ID != m3.Machine.ID || pubListAfter.Machines[0].Name != "法兰克福-主力" {
		t.Fatalf("unexpected public list after reorder+hide: %+v", pubListAfter.Machines)
	}
}

// TestMachineDeleteThreeStepBatchCleanupAndResume verifies AC-14 and data-model.md §3.3 on WITHOUT ROWID tables.
func TestMachineDeleteThreeStepBatchCleanupAndResume(t *testing.T) {
	// Use small DeleteBatchSize=5 to verify multi-batch deletion across all 6 WITHOUT ROWID tables.
	env := newTestEnv(t, envOpts{
		customCfg: func(cfg *machines.Config) {
			cfg.DeleteBatchSize = 5
		},
	})

	resp, body := env.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{
		"name": "待删除节点",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create machine: %d %s", resp.StatusCode, string(body))
	}
	var created machines.MachineKeyIssuedResponse
	_ = json.Unmarshal(body, &created)
	mid := created.Machine.ID

	// Insert a ping target and 17 rows into each of the 6 WITHOUT ROWID time-series tables (> 3 batches of 5).
	nowUnix := env.Now().Unix()
	if _, err := env.store.Writer.Exec(
		`INSERT INTO ping_targets (id, name, type, address, port, enabled, deleting, scope, sort_order, created_at, updated_at)
		 VALUES ('pt-del', '广东电信', 'icmp', '202.96.128.86', NULL, 1, 0, 'selected', 1, ?, ?)`,
		nowUnix, nowUnix,
	); err != nil {
		t.Fatalf("insert ping target: %v", err)
	}
	if _, err := env.store.Writer.Exec(`INSERT INTO ping_target_machines (target_id, machine_id) VALUES ('pt-del', ?)`, mid); err != nil {
		t.Fatalf("insert ping_target_machines: %v", err)
	}

	for i := 0; i < 17; i++ {
		ts30 := int64(1797500000 + i*30)
		ts60 := int64(1797500000 + i*60)
		ts300 := int64(1797500000 + i*300)
		ts3600 := int64(1797500000 + i*3600)

		if _, err := env.store.Writer.Exec(
			`INSERT INTO metrics_30s VALUES (?, ?, 10, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 1, 1, 10)`,
			mid, ts30,
		); err != nil {
			t.Fatalf("insert metrics_30s: %v", err)
		}
		if _, err := env.store.Writer.Exec(
			`INSERT INTO metrics_5m VALUES (?, ?, 10, 10, 15, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 0, 0, 1, 1, 10)`,
			mid, ts300,
		); err != nil {
			t.Fatalf("insert metrics_5m: %v", err)
		}
		if _, err := env.store.Writer.Exec(
			`INSERT INTO metrics_1h VALUES (?, ?, 12, 10, 15, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 0, 0, 1, 1, 10)`,
			mid, ts3600,
		); err != nil {
			t.Fatalf("insert metrics_1h: %v", err)
		}
		if _, err := env.store.Writer.Exec(
			`INSERT INTO ping_1m VALUES (?, 'pt-del', ?, 60, 0, 0, 10, 12, 15, 1)`,
			mid, ts60,
		); err != nil {
			t.Fatalf("insert ping_1m: %v", err)
		}
		if _, err := env.store.Writer.Exec(
			`INSERT INTO ping_5m VALUES (?, 'pt-del', ?, 300, 0, 0, 10, 12, 15, 1)`,
			mid, ts300,
		); err != nil {
			t.Fatalf("insert ping_5m: %v", err)
		}
		if _, err := env.store.Writer.Exec(
			`INSERT INTO ping_1h VALUES (?, 'pt-del', ?, 3600, 0, 0, 10, 12, 15, 1)`,
			mid, ts3600,
		); err != nil {
			t.Fatalf("insert ping_1h: %v", err)
		}
	}

	delResp, delBody := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+mid, nil)
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE machine = %d %s, want 204", delResp.StatusCode, string(delBody))
	}

	// Repeating DELETE must return 404 MACHINE_NOT_FOUND.
	delResp2, _ := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+mid, nil)
	if delResp2.StatusCode != http.StatusNotFound {
		t.Fatalf("second DELETE status = %d, want 404", delResp2.StatusCode)
	}

	// Verify 0 rows remain across machines, ping_target_machines, and all 6 time-series tables.
	for _, tbl := range []string{"machines", "ping_target_machines", "metrics_30s", "metrics_5m", "metrics_1h", "ping_1m", "ping_5m", "ping_1h"} {
		col := "machine_id"
		if tbl == "machines" {
			col = "id"
		}
		var cnt int
		if err := env.store.Reader.QueryRow("SELECT COUNT(*) FROM "+tbl+" WHERE "+col+" = ?", mid).Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if cnt != 0 {
			t.Fatalf("table %s still has %d rows for deleted machine %s", tbl, cnt, mid)
		}
	}

	// Also verify ResumePendingDeletions cleans up a tombstoned (deleting = 1) row left behind by an interrupted run.
	tombHash, _ := machines.GenerateUnissuedKeyHash()
	if _, err := env.store.Writer.Exec(
		`INSERT INTO machines (id, name, key_hash, is_public, deleting, sort_order, key_rotated_at, created_at, updated_at)
		 VALUES ('m-interrupted', '残余机器', ?, 1, 1, 1, ?, ?, ?)`,
		tombHash, nowUnix, nowUnix, nowUnix,
	); err != nil {
		t.Fatalf("insert tombstoned machine: %v", err)
	}
	if _, err := env.store.Writer.Exec(
		`INSERT INTO metrics_30s VALUES ('m-interrupted', 1797500030, 10, 1, 1, 1, 100, 200, 0, 0, 100, 200, 0, 0, 0, 0, 1, 1, 10)`,
	); err != nil {
		t.Fatalf("insert residual metrics_30s: %v", err)
	}
	if err := env.machinesSvc.ResumePendingDeletions(context.Background()); err != nil {
		t.Fatalf("ResumePendingDeletions: %v", err)
	}
	var residual int
	_ = env.store.Reader.QueryRow("SELECT COUNT(*) FROM machines WHERE id = 'm-interrupted'").Scan(&residual)
	if residual != 0 {
		t.Fatalf("expected ResumePendingDeletions to remove tombstoned row, residual=%d", residual)
	}
}

// TestAC8_EmptyAdminSubsStillServesPublicMachines200 verifies NNK-10 follow-up #4 (AC-8 remaining part).
func TestAC8_EmptyAdminSubsStillServesPublicMachines200(t *testing.T) {
	sharedDir := t.TempDir()

	// Seed one public machine and one private machine with an active admin first.
	env1 := newTestEnv(t, envOpts{existingDataDir: sharedDir, adminSubsCSV: "admin-1"})
	r1, _ := env1.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "公开机-01", "is_public": true})
	if r1.StatusCode != http.StatusCreated {
		t.Fatalf("create public machine: %d", r1.StatusCode)
	}
	r2, _ := env1.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": "私有管理机", "is_public": false})
	if r2.StatusCode != http.StatusCreated {
		t.Fatalf("create private machine: %d", r2.StatusCode)
	}
	env1.Close()

	// Restart panel against the same database with empty ADMIN_SUBS="".
	env2 := newTestEnv(t, envOpts{existingDataDir: sharedDir, omitAdminSubs: true, adminSubsCSV: ""})

	pubResp, pubBody := env2.publicGET("/api/v1/public/machines")
	if pubResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/public/machines with empty ADMIN_SUBS status = %d (%s), want 200", pubResp.StatusCode, string(pubBody))
	}
	var list machines.PublicMachineListResponse
	if err := json.Unmarshal(pubBody, &list); err != nil {
		t.Fatalf("decode public machines: %v", err)
	}
	if len(list.Machines) != 1 || list.Machines[0].Name != "公开机-01" {
		t.Fatalf("expected 1 public machine when ADMIN_SUBS is empty, got %+v", list.Machines)
	}
}
