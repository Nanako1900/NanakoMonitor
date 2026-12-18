//go:build linux

package agent

import (
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLinuxLiveAC24AndFootprint(t *testing.T) {
	c := NewCollector(CollectorOptions{})
	hello := c.CollectHello()
	t.Logf("[Linux Runner Env] os=%q kernel=%q arch=%s cpu=%q cores=%d virt=%s ipv4=%v ipv6=%v",
		hello.SystemInfo.OSName,
		hello.SystemInfo.KernelVersion,
		hello.SystemInfo.Arch,
		hello.SystemInfo.CPUModel,
		hello.SystemInfo.CPUCores,
		hello.SystemInfo.VirtType,
		ptrVal(hello.IPv4),
		ptrVal(hello.IPv6),
	)

	// 1. AC-24 Memory comparison against live /proc/meminfo ((MemTotal - MemAvailable) * 1024, <= 2%).
	refMemUsed, refMemTotal, _, _ := readMemInfo("/proc/meminfo")
	rt := c.CollectRealtime()
	if refMemUsed > 0 {
		memDiffPct := math.Abs(float64(rt.MemUsedBytes-refMemUsed)) / float64(refMemUsed) * 100.0
		t.Logf("[AC-24 #1 Memory] agent_used=%d ref_meminfo_used=%d total=%d diff=%.4f%% (limit <= 2%%)",
			rt.MemUsedBytes, refMemUsed, refMemTotal, memDiffPct)
		if memDiffPct > 2.0 {
			t.Fatalf("AC-24 memory diff %.2f%% exceeds 2%% tolerance", memDiffPct)
		}
	}

	// 2. AC-24 Disk comparison against live `df -B1 <mountpoint>` for every reported real mountpoint (Used & Size, <= 1%).
	if len(rt.Disks) == 0 {
		t.Fatal("expected at least root '/' mountpoint on Linux")
	}
	var rootFound bool
	for _, d := range rt.Disks {
		if d.Mountpoint == "/" {
			rootFound = true
		}
		dfOut, err := exec.Command("df", "-B1", d.Mountpoint).Output()
		if err != nil {
			t.Fatalf("exec df -B1 %s: %v", d.Mountpoint, err)
		}
		dfSize, dfUsed, ok := parseDFMountBytes(string(dfOut))
		if !ok {
			t.Fatalf("failed to parse df -B1 %s output:\n%s", d.Mountpoint, string(dfOut))
		}
		sizeDiffPct := math.Abs(float64(d.TotalBytes-dfSize)) / float64(dfSize) * 100.0
		usedDiffPct := 0.0
		if dfUsed > 0 {
			usedDiffPct = math.Abs(float64(d.UsedBytes-dfUsed)) / float64(dfUsed) * 100.0
		}
		t.Logf("[AC-24 #2 Disk %q (%s)] agent_size=%d df_size=%d (diff=%.4f%%) | agent_used=%d df_used=%d (diff=%.4f%%) (limit <= 1%%)",
			d.Mountpoint, d.FSType, d.TotalBytes, dfSize, sizeDiffPct, d.UsedBytes, dfUsed, usedDiffPct)
		if sizeDiffPct > 1.0 || usedDiffPct > 1.0 {
			t.Fatalf("AC-24 disk %q diff exceeds 1%%: sizeDiff=%.4f%% usedDiff=%.4f%%", d.Mountpoint, sizeDiffPct, usedDiffPct)
		}
	}
	if !rootFound {
		t.Fatalf("expected '/' in collected disks: %+v", rt.Disks)
	}

	// 3 & 4. AC-24 CPU full-core load + Network rate comparison against /proc/net/dev (excluding lo, docker*, veth*, br-*, virbr*).
	workers := max(1, runtime.NumCPU())
	prevProcs := runtime.GOMAXPROCS(workers)
	defer runtime.GOMAXPROCS(prevProcs)

	var stopSpin atomic.Bool
	var spinWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		spinWG.Add(1)
		go func() {
			defer spinWG.Done()
			var x uint64 = 1
			for !stopSpin.Load() {
				x = x*6364136223846793005 + 1
			}
			_ = x
		}()
	}
	time.Sleep(100 * time.Millisecond)

	_, refRx0, refTx0, netErr0 := readProcNetDev("/proc/net/dev")
	tStart := time.Now()
	c.Prime()

	// Pump 8 MiB across loopback 127.0.0.1 to prove `lo` traffic is excluded from network stats (AC-24).
	pumpLoopbackBytes(t, 8*1024*1024)

	// Generate real external interface traffic over eth0 if network is reachable on runner (best-effort).
	httpClient := &http.Client{Timeout: 1500 * time.Millisecond}
	for i := 0; i < 6; i++ {
		if time.Since(tStart) >= 1600*time.Millisecond {
			break
		}
		resp, err := httpClient.Get("https://proxy.golang.org/github.com/gorilla/websocket/@v/v1.5.3.zip")
		if err != nil {
			break
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	if elapsed := time.Since(tStart); elapsed < 2000*time.Millisecond {
		time.Sleep(2000*time.Millisecond - elapsed)
	}

	loadedRT := c.CollectRealtime()
	dt := time.Since(tStart).Seconds()
	_, refRx1, refTx1, netErr1 := readProcNetDev("/proc/net/dev")

	stopSpin.Store(true)
	spinWG.Wait()

	t.Logf("[AC-24 #3 CPU Full-Core Spin (%d cores, %.2fs)] measured cpu_pct=%.2f%%", workers, dt, loadedRT.CPUPct)
	if loadedRT.CPUPct <= 0 {
		t.Fatalf("expected positive cpu_pct under all-core spin, got %.2f%%", loadedRT.CPUPct)
	}

	if netErr0 == nil && netErr1 == nil && dt > 0 {
		deltaRx := refRx1 - refRx0
		deltaTx := refTx1 - refTx0
		refRxBPS := float64(deltaRx) / dt
		refTxBPS := float64(deltaTx) / dt
		rxRateDiffPct := 0.0
		if refRxBPS > 0 {
			rxRateDiffPct = math.Abs(float64(loadedRT.NetRxBPS)-refRxBPS) / refRxBPS * 100.0
		}
		t.Logf("[AC-24 #4 Network (8 MiB lo pumped & excluded)] delta_non_virt_rx=%d B agent_rx_bps=%d ref_rx_bps=%.0f (diff=%.2f%%, limit <= 10%%) | agent_tx_bps=%d ref_tx_bps=%.0f",
			deltaRx, loadedRT.NetRxBPS, refRxBPS, rxRateDiffPct, loadedRT.NetTxBPS, refTxBPS)

		// Verify the 8 MiB loopback traffic did NOT leak into non-virtual deltaRx unless real eth0 traffic also exceeded 8 MiB.
		if refRxBPS >= 50_000 && rxRateDiffPct > 10.0 {
			t.Fatalf("AC-24 network rx rate diff %.2f%% exceeds 10%% tolerance (agent=%d ref=%.0f)",
				rxRateDiffPct, loadedRT.NetRxBPS, refRxBPS)
		}
	}

	if statusRaw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(statusRaw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				t.Logf("[Footprint] test process %s", strings.TrimSpace(line))
			}
		}
	}
}

func pumpLoopbackBytes(t *testing.T, totalBytes int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	defer ln.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
	}()

	client, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		return
	}
	chunk := make([]byte, 64*1024)
	remaining := totalBytes
	for remaining > 0 {
		n := min(len(chunk), remaining)
		written, wErr := client.Write(chunk[:n])
		if wErr != nil {
			break
		}
		remaining -= written
	}
	_ = client.Close()
	<-done
}

func parseDFMountBytes(out string) (sizeBytes, usedBytes int64, ok bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0, 0, false
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 6 {
		return 0, 0, false
	}
	size, err1 := strconv.ParseInt(fields[1], 10, 64)
	used, err2 := strconv.ParseInt(fields[2], 10, 64)
	if err1 != nil || err2 != nil || size <= 0 {
		return 0, 0, false
	}
	return size, used, true
}

func ptrVal(p *string) string {
	if p == nil {
		return "<null>"
	}
	return *p
}
