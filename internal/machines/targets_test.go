package machines_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const targetsPath = "/api/v1/admin/ping-targets"

func (e *testEnv) createMachine(name string) machines.MachineKeyIssuedResponse {
	e.t.Helper()
	resp, body := e.adminJSONRequest(http.MethodPost, "/api/v1/admin/machines", map[string]any{"name": name})
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("create machine %s = %d %s", name, resp.StatusCode, body)
	}
	var out machines.MachineKeyIssuedResponse
	if err := json.Unmarshal(body, &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// targetRequest sends a target request, checks the status and decodes a successful response.
func (e *testEnv) targetRequest(method, path string, body any, wantStatus int) machines.AdminPingTarget {
	e.t.Helper()
	resp, raw := e.adminJSONRequest(method, path, body)
	if resp.StatusCode != wantStatus {
		e.t.Fatalf("%s %s %v = %d %s, want %d", method, path, body, resp.StatusCode, raw, wantStatus)
	}
	var out machines.AdminPingTarget
	if wantStatus < 300 && wantStatus != http.StatusNoContent {
		if err := json.Unmarshal(raw, &out); err != nil {
			e.t.Fatal(err)
		}
	}
	return out
}

func (e *testEnv) listTargets() []machines.AdminPingTarget {
	e.t.Helper()
	resp, raw := e.adminJSONRequest(http.MethodGet, targetsPath, nil)
	var out machines.AdminPingTargetListResponse
	if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("list targets = %d %s (%v)", resp.StatusCode, raw, err)
	}
	return out.Targets
}

// connectAgent completes the hello handshake and returns the connection and the first targets_sync.
func (e *testEnv) connectAgent(key string) (*websocket.Conn, protocol.TargetsSyncPayload) {
	e.t.Helper()
	conn, _, err := dialAgentWS(e.srv.URL, key, "1", nil)
	if err != nil {
		e.t.Fatalf("dial agent ws: %v", err)
	}
	e.t.Cleanup(func() { _ = conn.Close() })
	sendAgentFrame(e.t, conn, protocol.TypeHello, e.Now().Unix(), sampleHelloPayload())
	if f := readAgentFrame(e.t, conn); f.Type != protocol.TypeWelcome {
		e.t.Fatalf("first frame = %s, want welcome", f.Type)
	}
	return conn, readTargetsSync(e.t, conn)
}

func readTargetsSync(t *testing.T, conn *websocket.Conn) protocol.TargetsSyncPayload {
	t.Helper()
	f := readAgentFrame(t, conn)
	var p protocol.TargetsSyncPayload
	if err := f.DecodePayload(&p); err != nil || f.Type != protocol.TypeTargetsSync {
		t.Fatalf("frame = %s (%v), want targets_sync", f.Type, err)
	}
	return p
}

func targetIDs(p protocol.TargetsSyncPayload) []string {
	ids := []string{}
	for _, t := range p.Targets {
		ids = append(ids, t.TargetID)
	}
	return ids
}

func TestSeedPresetTargets_OnlyOnce_AC30(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if err := env.machinesSvc.SeedPresetTargets(ctx); err != nil {
		t.Fatal(err)
	}

	targets := env.listTargets()
	want := []string{
		"北京电信 106.37.71.253", "北京联通 123.125.81.6", "北京移动 221.179.155.161",
		"上海电信 202.96.209.133", "上海联通 210.22.97.1", "上海移动 211.136.112.200",
		"广州电信 202.96.128.86", "广州联通 210.21.196.6", "广州移动 211.136.192.6",
	}
	var got []string
	for _, tg := range targets {
		got = append(got, tg.Name+" "+tg.Address)
		if tg.Type != "icmp" || tg.Port != nil || !tg.Enabled || tg.Scope != "all" || tg.MachineIDs == nil {
			t.Fatalf("unexpected preset %+v", tg)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("presets = %v", got)
	}

	// Presets behave like any other target, and a restart never brings a deleted or edited one back.
	env.targetRequest(http.MethodDelete, targetsPath+"/"+targets[0].ID, nil, http.StatusNoContent)
	env.targetRequest(http.MethodPatch, targetsPath+"/"+targets[1].ID, map[string]any{"name": "改名"}, http.StatusOK)
	if err := env.machinesSvc.SeedPresetTargets(ctx); err != nil {
		t.Fatal(err)
	}
	if after := env.listTargets(); len(after) != 8 || after[0].Name != "改名" {
		t.Fatalf("targets after restart = %+v", after)
	}
}

func TestPingTargetCRUDAndValidation_AC31_AC32(t *testing.T) {
	env := newTestEnv(t)
	if got := env.listTargets(); got == nil || len(got) != 0 {
		t.Fatalf("empty list = %#v, want []", got)
	}
	m1, m2 := env.createMachine("m1").Machine.ID, env.createMachine("m2").Machine.ID
	deleting := env.createMachine("deleting").Machine.ID
	if _, err := env.store.Writer.Exec("UPDATE machines SET deleting = 1 WHERE id = ?", deleting); err != nil {
		t.Fatal(err)
	}

	valid := map[string]any{"name": " 目标 ", "type": "tcp", "address": "example.com", "port": 443, "scope": "selected", "machine_ids": []string{m2, m1}}
	with := func(kv ...any) map[string]any {
		out := map[string]any{}
		for k, v := range valid {
			out[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] == "<omit>" {
				delete(out, kv[i].(string))
			} else {
				out[kv[i].(string)] = kv[i+1]
			}
		}
		return out
	}

	for name, body := range map[string]any{
		"missing name":          with("name", "<omit>"),
		"missing type":          with("type", "<omit>"),
		"missing address":       with("address", "<omit>"),
		"missing scope":         with("scope", "<omit>"),
		"blank name":            with("name", "  "),
		"51 rune name":          with("name", strings.Repeat("名", 51)),
		"unknown type":          with("type", "http"),
		"bad IPv4":              with("address", "256.1.1.1"),
		"address with port":     with("address", "1.1.1.1:80"),
		"address with scheme":   with("address", "https://example.com"),
		"shell metacharacters":  with("address", "1.1.1.1;reboot"),
		"tcp without port":      with("port", "<omit>"),
		"tcp port 0":            with("port", 0),
		"tcp port 65536":        with("port", 65536),
		"fractional port":       with("port", 80.5),
		"icmp with port":        with("type", "icmp"),
		"unknown scope":         with("scope", "some"),
		"selected, no machines": with("machine_ids", "<omit>"),
		"selected, empty":       with("machine_ids", []string{}),
		"selected, null":        with("machine_ids", nil),
		"duplicate machine":     with("machine_ids", []string{m1, m1}),
		"unknown machine":       with("machine_ids", []string{m1, "nope"}),
		"machine being deleted": with("machine_ids", []string{m1, deleting}),
		"all with machines":     with("scope", "all"),
		"null enabled":          with("enabled", nil),
		"unknown field":         with("command", "id"),
		"not JSON":              "{",
	} {
		resp, raw := env.adminJSONRequest(http.MethodPost, targetsPath, body)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "VALIDATION_ERROR") {
			t.Errorf("%s: POST = %d %s, want 400 VALIDATION_ERROR", name, resp.StatusCode, raw)
		}
	}
	if got := env.listTargets(); len(got) != 0 {
		t.Fatalf("a rejected request left %+v behind", got)
	}

	created := env.targetRequest(http.MethodPost, targetsPath, valid, http.StatusCreated)
	if created.Name != "目标" || created.Port == nil || *created.Port != 443 || !created.Enabled || created.SortOrder != 1 ||
		!slices.Equal(created.MachineIDs, []string{m1, m2}) {
		t.Fatalf("created = %+v", created)
	}
	path := targetsPath + "/" + created.ID
	for _, addr := range []string{"1.1.1.1", "2606:4700:4700::1111", "xn--fiqs8s.example"} {
		if got := env.targetRequest(http.MethodPatch, path, map[string]any{"address": addr}, http.StatusOK); got.Address != addr {
			t.Fatalf("address = %q, want %q", got.Address, addr)
		}
	}

	for name, body := range map[string]any{
		"empty":                  map[string]any{},
		"null name":              map[string]any{"name": nil},
		"null port on tcp":       map[string]any{"port": nil},
		"all with machines":      map[string]any{"scope": "all", "machine_ids": []string{m1}},
		"remove all machines":    map[string]any{"machine_ids": []string{}},
		"unknown machine":        map[string]any{"machine_ids": []string{"nope"}},
		"icmp with port":         map[string]any{"type": "icmp", "port": 80},
		"bad address, good name": map[string]any{"name": "x", "address": "256.1.1.1"},
	} {
		resp, raw := env.adminJSONRequest(http.MethodPatch, path, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: PATCH = %d %s, want 400", name, resp.StatusCode, raw)
		}
	}
	if got := env.listTargets()[0]; got.Name != "目标" || !slices.Equal(got.MachineIDs, []string{m1, m2}) {
		t.Fatalf("a rejected PATCH changed the target: %+v", got)
	}

	// Switching the type keeps address and scope; ICMP drops the port, TCP requires one.
	if got := env.targetRequest(http.MethodPatch, path, map[string]any{"type": "icmp"}, http.StatusOK); got.Port != nil {
		t.Fatalf("icmp target kept port %d", *got.Port)
	}
	env.targetRequest(http.MethodPatch, path, map[string]any{"type": "tcp"}, http.StatusBadRequest)
	env.targetRequest(http.MethodPatch, path, map[string]any{"type": "tcp", "port": 22}, http.StatusOK)
	if got := env.targetRequest(http.MethodPatch, path, map[string]any{"scope": "all"}, http.StatusOK); got.Scope != "all" || len(got.MachineIDs) != 0 {
		t.Fatalf("after scope=all: %+v", got)
	}
	env.targetRequest(http.MethodPatch, path, map[string]any{"scope": "selected"}, http.StatusBadRequest)
	env.targetRequest(http.MethodPatch, path, map[string]any{"scope": "selected", "machine_ids": []string{m1}}, http.StatusOK)

	// Deleting the last machine leaves an empty selection. The target can still be edited and disabled.
	if resp, raw := env.adminJSONRequest(http.MethodDelete, "/api/v1/admin/machines/"+m1, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete machine = %d %s", resp.StatusCode, raw)
	}
	if got := env.targetRequest(http.MethodPatch, path, map[string]any{"enabled": false}, http.StatusOK); got.Enabled || len(got.MachineIDs) != 0 {
		t.Fatalf("after the last machine was deleted: %+v", got)
	}

	env.targetRequest(http.MethodDelete, path, nil, http.StatusNoContent)
	for _, method := range []string{http.MethodDelete, http.MethodPatch} {
		resp, raw := env.adminJSONRequest(method, path, map[string]any{"name": "x"})
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), "TARGET_NOT_FOUND") {
			t.Fatalf("%s a deleted target = %d %s, want 404 TARGET_NOT_FOUND", method, resp.StatusCode, raw)
		}
	}
}

func TestPingTargetRoutesRequireAdminAndSameOrigin(t *testing.T) {
	env := newTestEnv(t)
	for _, c := range []struct {
		method, path string
		cookie       bool
		want         int
	}{
		{http.MethodGet, targetsPath, false, http.StatusUnauthorized},
		{http.MethodPost, targetsPath, false, http.StatusUnauthorized},
		{http.MethodPatch, targetsPath + "/x", false, http.StatusUnauthorized},
		{http.MethodDelete, targetsPath + "/x", false, http.StatusUnauthorized},
		{http.MethodPost, targetsPath, true, http.StatusForbidden},
		{http.MethodPatch, targetsPath + "/x", true, http.StatusForbidden},
		{http.MethodDelete, targetsPath + "/x", true, http.StatusForbidden},
	} {
		req, _ := http.NewRequest(c.method, env.srv.URL+c.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		if c.cookie {
			req.AddCookie(env.adminCookie)
			req.Header.Set("Origin", "https://evil.example")
		} else {
			req.Header.Set("Origin", env.srv.URL)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s (cookie=%v) = %d, want %d", c.method, c.path, c.cookie, resp.StatusCode, c.want)
		}
	}
}

func TestTargetsSync_ReachesAffectedAgentsOnly_AC33_AC44(t *testing.T) {
	env := newTestEnv(t)
	m1, m2 := env.createMachine("m1"), env.createMachine("m2")
	c1, first := env.connectAgent(m1.AgentKey)
	c2, _ := env.connectAgent(m2.AgentKey)
	if first.Targets == nil || len(first.Targets) != 0 {
		t.Fatalf("initial targets = %#v, want []", first.Targets)
	}

	start := time.Now()
	tg := env.targetRequest(http.MethodPost, targetsPath, map[string]any{
		"name": "仅 m1", "type": "tcp", "address": "example.com", "port": 443, "scope": "selected", "machine_ids": []string{m1.Machine.ID},
	}, http.StatusCreated)
	path := targetsPath + "/" + tg.ID

	// The frame carries the 4 probe fields and nothing else (AC-44).
	f := readAgentFrame(t, c1)
	elapsed := time.Since(start)
	var payload struct {
		Targets []map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(f.Payload, &payload); err != nil || len(payload.Targets) != 1 {
		t.Fatalf("targets_sync = %s (%v)", f.Payload, err)
	}
	got := payload.Targets[0]
	if len(got) != 4 || got["target_id"] != tg.ID || got["type"] != "tcp" || got["address"] != "example.com" || got["port"] != 443.0 {
		t.Fatalf("target = %v, want exactly target_id, type, address, port", got)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("targets_sync took %v", elapsed)
	}
	t.Logf("create request to targets_sync on the agent: %v", elapsed)

	// Moving the target notifies the machine that loses it as well as the one that gains it. This is the
	// first frame m2 receives, so the create above did not reach it.
	env.targetRequest(http.MethodPatch, path, map[string]any{"machine_ids": []string{m2.Machine.ID}}, http.StatusOK)
	if ids := targetIDs(readTargetsSync(t, c1)); len(ids) != 0 {
		t.Fatalf("m1 still probes %v", ids)
	}
	if ids := targetIDs(readTargetsSync(t, c2)); !slices.Equal(ids, []string{tg.ID}) {
		t.Fatalf("m2 targets = %v", ids)
	}

	env.targetRequest(http.MethodPatch, path, map[string]any{"enabled": false}, http.StatusOK)
	if ids := targetIDs(readTargetsSync(t, c2)); len(ids) != 0 {
		t.Fatalf("m2 still probes the disabled target: %v", ids)
	}
	env.targetRequest(http.MethodPatch, path, map[string]any{"enabled": true, "scope": "all"}, http.StatusOK)
	for _, c := range []*websocket.Conn{c1, c2} {
		if ids := targetIDs(readTargetsSync(t, c)); !slices.Equal(ids, []string{tg.ID}) {
			t.Fatalf("scope=all targets = %v", ids)
		}
	}
	env.targetRequest(http.MethodDelete, path, nil, http.StatusNoContent)
	for _, c := range []*websocket.Conn{c1, c2} {
		if ids := targetIDs(readTargetsSync(t, c)); len(ids) != 0 {
			t.Fatalf("targets after delete = %v", ids)
		}
	}
}

// Overlapping edits must leave the agent with the final state, whatever order the pushes run in.
func TestTargetsSync_ConcurrentUpdatesEndWithLatestList(t *testing.T) {
	env := newTestEnv(t)
	conn, _ := env.connectAgent(env.createMachine("m").AgentKey)

	const n = 20
	done := make(chan struct{})
	for i := range n {
		go func() {
			defer func() { done <- struct{}{} }()
			env.targetRequest(http.MethodPost, targetsPath, map[string]any{
				"name": fmt.Sprintf("t%d", i), "type": "icmp", "address": "192.0.2.1", "scope": "all",
			}, http.StatusCreated)
		}()
	}
	for range n {
		<-done
	}
	var last protocol.TargetsSyncPayload
	for range n {
		last = readTargetsSync(t, conn)
	}
	if len(last.Targets) != n {
		t.Fatalf("last targets_sync has %d targets, want %d", len(last.Targets), n)
	}
}

func TestDeletePingTarget_PurgesHistoryAndResumes_AC38(t *testing.T) {
	env := newTestEnv(t, envOpts{customCfg: func(cfg *machines.Config) { cfg.DeleteBatchSize = 5 }})
	mid := env.createMachine("m").Machine.ID
	create := func(name string) string {
		return env.targetRequest(http.MethodPost, targetsPath, map[string]any{
			"name": name, "type": "icmp", "address": "192.0.2.1", "scope": "selected", "machine_ids": []string{mid},
		}, http.StatusCreated).ID
	}
	fill := func(tid string) {
		for _, table := range []string{"ping_1m", "ping_5m", "ping_1h"} {
			for i := range 17 {
				if _, err := env.store.Writer.Exec("INSERT INTO "+table+" VALUES (?, ?, ?, 60, 0, 0, 10, 12, 15, 1)", mid, tid, 1797500000+i*3600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	count := func(tid string) (n int) {
		if err := env.store.Reader.QueryRow(`
			SELECT (SELECT COUNT(*) FROM ping_1m WHERE target_id = ?1) + (SELECT COUNT(*) FROM ping_5m WHERE target_id = ?1)
			     + (SELECT COUNT(*) FROM ping_1h WHERE target_id = ?1) + (SELECT COUNT(*) FROM ping_target_machines WHERE target_id = ?1)
			     + (SELECT COUNT(*) FROM ping_targets WHERE id = ?1)`, tid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	gone, kept, interrupted := create("gone"), create("kept"), create("interrupted")
	for _, id := range []string{gone, kept, interrupted} {
		fill(id)
	}

	env.targetRequest(http.MethodDelete, targetsPath+"/"+gone, nil, http.StatusNoContent)
	if n := count(gone); n != 0 {
		t.Fatalf("%d rows left after delete", n)
	}

	// A crash between the tombstone and the purge hides the target; the next start finishes the job.
	if _, err := env.store.Writer.Exec("UPDATE ping_targets SET deleting = 1 WHERE id = ?", interrupted); err != nil {
		t.Fatal(err)
	}
	if got := env.listTargets(); len(got) != 1 || got[0].ID != kept {
		t.Fatalf("list = %+v, want only %s", got, kept)
	}
	if err := env.machinesSvc.ResumePendingDeletions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(interrupted); n != 0 {
		t.Fatalf("%d rows left after resume", n)
	}
	if n := count(kept); n != 3*17+2 {
		t.Fatalf("the other target has %d rows, want %d", n, 3*17+2)
	}
}
