package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

func TestNanakoAgentBinaryLifecycleAC45AndFootprint(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "nanako-agent")
	buildCmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", binPath, ".")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build nanako-agent: %v\n%s", err, string(out))
	}

	// 1. Verify --version prints compiled version and exits 0.
	verOut, err := exec.Command(binPath, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("nanako-agent --version failed: %v\n%s", err, string(verOut))
	}
	if strings.TrimSpace(string(verOut)) != version.Version {
		t.Fatalf("unexpected --version output: %q, want %q", strings.TrimSpace(string(verOut)), version.Version)
	}

	// 2. Verify plain http:// is rejected with exit 1 when --insecure-http is omitted, without logging key (AC-45, AC-46).
	const secretKey = "nm_LiveBinarySecretKeyDoNotLeakMe123456789"
	rejectCmd := exec.Command(binPath)
	rejectCmd.Env = append(os.Environ(),
		"NANAKO_SERVER_URL=http://127.0.0.1:19999",
		"NANAKO_AGENT_KEY="+secretKey,
	)
	rejectOut, rejectErr := rejectCmd.CombinedOutput()
	if rejectErr == nil {
		t.Fatal("expected non-zero exit for http:// without --insecure-http (AC-45)")
	}
	if strings.Contains(string(rejectOut), secretKey) {
		t.Fatalf("secret key leaked in error output: %s", string(rejectOut))
	}

	// 3. Spawn standalone nanako-agent process against a real local WebSocket fake panel,
	// verify hello + periodic realtime frames, measure RSS & CPU time, and test SIGTERM shutdown.
	upgrader := websocket.Upgrader{
		CheckOrigin: func(*http.Request) bool { return true },
	}
	gotHelloCh := make(chan protocol.HelloPayload, 1)
	gotSecondRealtimeCh := make(chan protocol.RealtimeMetrics, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != protocol.AgentWSPath || r.Header.Get("Authorization") != "Bearer "+secretKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()

		rtCount := 0
		for {
			_, raw, err := ws.ReadMessage()
			if err != nil {
				return
			}
			env, err := protocol.UnmarshalEnvelope(raw)
			if err != nil {
				return
			}
			switch env.Type {
			case protocol.TypeHello:
				var h protocol.HelloPayload
				if err := env.DecodePayload(&h); err == nil {
					select {
					case gotHelloCh <- h:
					default:
					}
				}
				welcomeRaw, _ := protocol.MarshalEnvelope(protocol.TypeWelcome, time.Now().UTC().Unix(), protocol.WelcomePayload{
					MachineID:           "0198c4a1-1111-7000-8000-000000000001",
					ServerTime:          time.Now().UTC().Unix(),
					RealtimeIntervalSec: 2,
					MetricsIntervalSec:  30,
					PingIntervalSec:     60,
				})
				_ = ws.WriteMessage(websocket.TextMessage, welcomeRaw)

			case protocol.TypeRealtime:
				var rt protocol.RealtimeMetrics
				if err := env.DecodePayload(&rt); err == nil {
					rtCount++
					if rtCount == 2 {
						select {
						case gotSecondRealtimeCh <- rt:
						default:
						}
					}
				}
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var procLogs bytes.Buffer
	proc := exec.CommandContext(ctx, binPath, "--insecure-http")
	proc.Env = append(os.Environ(),
		"NANAKO_SERVER_URL="+srv.URL,
		"NANAKO_AGENT_KEY="+secretKey,
	)
	proc.Stdout = &procLogs
	proc.Stderr = &procLogs

	startWall := time.Now()
	if err := proc.Start(); err != nil {
		t.Fatalf("start nanako-agent: %v", err)
	}

	select {
	case h := <-gotHelloCh:
		if h.AgentVersion != version.Version {
			t.Fatalf("unexpected hello AgentVersion: %q", h.AgentVersion)
		}
	case <-time.After(5 * time.Second):
		_ = proc.Process.Kill()
		t.Fatalf("timed out waiting for hello from live nanako-agent:\n%s", procLogs.String())
	}

	// Wait for the 2nd realtime tick (~2s) so the agent runs through a real sampling cycle before measuring RSS/CPU.
	select {
	case <-gotSecondRealtimeCh:
	case <-time.After(5 * time.Second):
		_ = proc.Process.Kill()
		t.Fatalf("timed out waiting for 2nd realtime tick:\n%s", procLogs.String())
	}

	// Measure RSS (KB) via `ps -o rss= -p <pid>` while process is actively running.
	var rssKB int64
	if psOut, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(proc.Process.Pid)).Output(); err == nil {
		rssKB, _ = strconv.ParseInt(strings.TrimSpace(string(psOut)), 10, 64)
	}

	// Send SIGTERM and verify clean exit 0.
	if err := proc.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	waitErr := proc.Wait()
	elapsed := time.Since(startWall)
	if waitErr != nil {
		t.Fatalf("expected clean exit 0 on SIGTERM, got %v\nlogs:\n%s", waitErr, procLogs.String())
	}

	if strings.Contains(procLogs.String(), secretKey) {
		t.Fatalf("secret key leaked in live process logs:\n%s", procLogs.String())
	}

	cpuTime := proc.ProcessState.UserTime() + proc.ProcessState.SystemTime()
	avgCPUPct := 0.0
	if elapsed > 0 {
		avgCPUPct = float64(cpuTime) / float64(elapsed) * 100.0
	}
	rssMB := float64(rssKB) / 1024.0
	t.Logf("[nanako-agent Live Footprint] pid=%d elapsed=%s rss=%d KB (%.2f MB) cpu_time=%s avg_cpu=%.3f%%",
		proc.Process.Pid, elapsed.Round(time.Millisecond), rssKB, rssMB, cpuTime, avgCPUPct)
}
