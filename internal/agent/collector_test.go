package agent

import (
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func TestCollectorFixedProcSamplesAC22AndAC24(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	procRoot := filepath.Join(root, "proc")
	sysRoot := filepath.Join(root, "sys")
	etcRoot := filepath.Join(root, "etc")
	runRoot := filepath.Join(root, "run")

	// Static metadata fixtures (/etc/os-release, /proc/sys/kernel/osrelease, /proc/cpuinfo, DMI).
	writeFixtureFile(t, filepath.Join(etcRoot, "os-release"), `
NAME="Debian GNU/Linux"
VERSION_ID="12"
PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"
`)
	writeFixtureFile(t, filepath.Join(procRoot, "sys", "kernel", "osrelease"), "6.1.0-28-amd64\n")
	writeFixtureFile(t, filepath.Join(procRoot, "cpuinfo"), `
processor	: 0
model name	: AMD EPYC 7763 64-Core Processor
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr hypervisor

processor	: 1
model name	: AMD EPYC 7763 64-Core Processor
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr hypervisor
`)
	writeFixtureFile(t, filepath.Join(sysRoot, "class", "dmi", "id", "sys_vendor"), "QEMU\n")
	writeFixtureFile(t, filepath.Join(sysRoot, "class", "dmi", "id", "product_name"), "Standard PC (Q35 + ICH9, 2009)\n")

	// Block device hierarchy under /sys/block:
	// - sda: eligible physical disk
	// - nvme0n1: eligible NVMe disk
	// - loop0, zram0: excluded virtual block devices
	// - dm-0: mapped over sda (non-empty slaves/ -> excluded to prevent double counting)
	// - dm-1: standalone volume (empty slaves/ -> included)
	for _, dir := range []string{
		filepath.Join(sysRoot, "block", "sda", "slaves"),
		filepath.Join(sysRoot, "block", "nvme0n1", "slaves"),
		filepath.Join(sysRoot, "block", "loop0", "slaves"),
		filepath.Join(sysRoot, "block", "zram0", "slaves"),
		filepath.Join(sysRoot, "block", "dm-0", "slaves", "sda"),
		filepath.Join(sysRoot, "block", "dm-1", "slaves"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}

	// Baseline t0 /proc/stat, /proc/diskstats, /proc/net/dev.
	// Note fields[8]=500 (guest) is already part of user=1000 in Linux /proc/stat.
	writeFixtureFile(t, filepath.Join(procRoot, "stat"),
		"cpu  1000 100 300 8000 200 50 50 300 500 0\ncpu0 500 50 150 4000 100 25 25 150 250 0\n")
	writeFixtureFile(t, filepath.Join(procRoot, "diskstats"), `
   8       0 sda 100 0 1000 50 200 0 2000 80 0 40 130
   8       1 sda1 90 0 900 45 180 0 1800 70 0 35 115
 259       0 nvme0n1 50 0 500 10 60 0 600 15 0 10 25
   7       0 loop0 10 0 99999 1 0 0 0 0 0 1 1
 252       0 zram0 10 0 88888 1 10 0 88888 1 0 1 1
 253       0 dm-0 100 0 1000 50 200 0 2000 80 0 40 130
 253       1 dm-1 10 0 100 5 20 0 200 8 0 4 13
`)
	writeFixtureFile(t, filepath.Join(procRoot, "net", "dev"), `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 999999999  1000    0    0    0     0          0         0 999999999  1000    0    0    0     0       0          0
docker0: 555555555  1000    0    0    0     0          0         0 444444444  1000    0    0    0     0       0          0
veth9a1b: 333333333 1000    0    0    0     0          0         0 222222222  1000    0    0    0     0       0          0
br-1234: 111111111  1000    0    0    0     0          0         0 111111111  1000    0    0    0     0       0          0
virbr0:   77777777  1000    0    0    0     0          0         0  66666666  1000    0    0    0     0       0          0
  eth0:1000000000   5000    0    0    0     0          0         0 500000000  4000    0    0    0     0       0          0
  ens4:  20000000    200    0    0    0     0          0         0  10000000   100    0    0    0     0       0          0
`)

	// Current instant metrics: loadavg, meminfo, mounts, sockets, PIDs, uptime.
	writeFixtureFile(t, filepath.Join(procRoot, "loadavg"), "1.42 1.18 0.95 2/215 4321\n")
	writeFixtureFile(t, filepath.Join(procRoot, "meminfo"), `
MemTotal:        4194304 kB
MemFree:          524288 kB
MemAvailable:    2097152 kB
Buffers:          131072 kB
Cached:          1441792 kB
SwapTotal:       1048576 kB
SwapFree:         786432 kB
`)
	// /proc/mounts includes:
	// - early boot rootfs overmounted by /dev/sda1 on /
	// - /mnt/data\040disk (with escaped space) on separate device st_dev=20
	// - /var/bind-root bind-mounted from st_dev=10 (must NOT double-count in top-level disk totals)
	// - /etc/hosts single-file bind mount (IsDir=false -> excluded)
	// - virtual filesystems tmpfs, overlay, squashfs, proc, sysfs, cgroup2 -> excluded
	writeFixtureFile(t, filepath.Join(procRoot, "mounts"), `
rootfs / rootfs rw 0 0
proc /proc proc rw,nosuid,nodev,noexec,relatime 0 0
sysfs /sys sysfs rw,nosuid,nodev,noexec,relatime 0 0
tmpfs /run tmpfs rw,nosuid,nodev 0 0
overlay /var/lib/docker/overlay2/abc/merged overlay rw 0 0
/dev/loop0 /snap/core22/100 squashfs ro,nodev,relatime 0 0
cgroup2 /sys/fs/cgroup cgroup2 rw 0 0
/dev/sda1 / ext4 rw,relatime 0 0
/dev/nvme0n1p1 /mnt/data\040disk xfs rw,relatime 0 0
/dev/sda1 /var/bind-root ext4 rw,relatime 0 0
/dev/sda1 /etc/hosts ext4 rw,relatime 0 0
`)
	writeFixtureFile(t, filepath.Join(procRoot, "net", "tcp"), "  sl  local_address rem_address   st\n   0: 0100007F:1F90 00000000:0000 0A\n   1: 0A000002:C350 01010101:01BB 01\n")
	writeFixtureFile(t, filepath.Join(procRoot, "net", "tcp6"), "  sl  local_address rem_address   st\n   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A\n")
	writeFixtureFile(t, filepath.Join(procRoot, "net", "udp"), "  sl  local_address rem_address   st\n   0: 0100007F:0035 00000000:0000 07\n")
	writeFixtureFile(t, filepath.Join(procRoot, "net", "udp6"), "  sl  local_address rem_address   st\n   0: 00000000000000000000000000000000:007B 00000000000000000000000000000000:0000 07\n")
	writeFixtureFile(t, filepath.Join(procRoot, "uptime"), "864210.78 1720000.12\n")

	for _, pid := range []string{"1", "42", "1088", "self", "tty"} {
		if err := os.MkdirAll(filepath.Join(procRoot, pid), 0o755); err != nil {
			t.Fatalf("MkdirAll pid %s: %v", pid, err)
		}
	}

	mockStats := map[string]MountStat{
		"/": {
			DevID:     10,
			IsDir:     true,
			Blocks:    10_485_760, // 40 GiB @ 4096B
			Bfree:     7_340_032,  // Used = 3,145,728 * 4096 = 12 GiB
			BlockSize: 4096,
		},
		"/mnt/data disk": {
			DevID:     20,
			IsDir:     true,
			Blocks:    26_214_400, // 100 GiB @ 4096B
			Bfree:     20_971_520, // Used = 5,242,880 * 4096 = 20 GiB
			BlockSize: 4096,
		},
		"/var/bind-root": {
			DevID:     10, // Same underlying st_dev as "/"
			IsDir:     true,
			Blocks:    10_485_760,
			Bfree:     7_340_032,
			BlockSize: 4096,
		},
		"/etc/hosts": {
			DevID:     10,
			IsDir:     false, // Single-file bind mount
			Blocks:    10_485_760,
			Bfree:     7_340_032,
			BlockSize: 4096,
		},
	}

	currTime := time.Unix(1797504480, 0).UTC()
	collector := NewCollector(CollectorOptions{
		ProcRoot:     procRoot,
		SysRoot:      sysRoot,
		EtcRoot:      etcRoot,
		RunRoot:      runRoot,
		RootDir:      root,
		AgentVersion: "v0.1.0",
		Arch:         "amd64",
		Now:          func() time.Time { return currTime },
		Statfs: func(mp string) (MountStat, error) {
			st, ok := mockStats[mp]
			if !ok {
				return MountStat{}, os.ErrNotExist
			}
			return st, nil
		},
		Interfaces: func() ([]InterfaceAddr, error) {
			return []InterfaceAddr{
				{
					Index: 1,
					Name:  "lo",
					Flags: net.FlagUp | net.FlagLoopback,
					Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")},
				},
				{
					Index: 2,
					Name:  "docker0",
					Flags: net.FlagUp,
					Addrs: []netip.Addr{netip.MustParseAddr("172.17.0.1"), netip.MustParseAddr("198.51.100.99")},
				},
				{
					Index: 3,
					Name:  "eth0",
					Flags: net.FlagUp,
					Addrs: []netip.Addr{
						netip.MustParseAddr("10.0.0.15"),
						netip.MustParseAddr("100.64.10.2"),  // CGNAT -> excluded
						netip.MustParseAddr("fe80::1"),      // Link-local -> excluded
						netip.MustParseAddr("fd12:3456::1"), // ULA -> excluded
						netip.MustParseAddr("203.0.113.10"),
						netip.MustParseAddr("2001:db8::10"),
					},
				},
			}, nil
		},
	})

	// Verify hello static metadata and dual-stack public IP extraction.
	hello := collector.CollectHello()
	if hello.AgentVersion != "v0.1.0" {
		t.Fatalf("AgentVersion = %q, want v0.1.0", hello.AgentVersion)
	}
	if hello.IPv4 == nil || *hello.IPv4 != "203.0.113.10" {
		t.Fatalf("IPv4 = %v, want 203.0.113.10", hello.IPv4)
	}
	if hello.IPv6 == nil || *hello.IPv6 != "2001:db8::10" {
		t.Fatalf("IPv6 = %v, want 2001:db8::10", hello.IPv6)
	}
	if hello.SystemInfo.OSName != "Debian GNU/Linux 12 (bookworm)" ||
		hello.SystemInfo.KernelVersion != "6.1.0-28-amd64" ||
		hello.SystemInfo.Arch != "amd64" ||
		hello.SystemInfo.CPUModel != "AMD EPYC 7763 64-Core Processor" ||
		hello.SystemInfo.CPUCores != 2 ||
		hello.SystemInfo.VirtType != "kvm" {
		t.Fatalf("unexpected SystemInfo: %+v", hello.SystemInfo)
	}

	// Prime baseline counters at t0, then advance 2 seconds to t0+2s.
	collector.Prime()
	currTime = currTime.Add(2 * time.Second)

	// Advance /proc/stat by delta_total = 400 (delta_idle = 220, delta_iowait = 20 -> busy = 160 -> 40.00%).
	writeFixtureFile(t, filepath.Join(procRoot, "stat"),
		"cpu  1120 100 330 8220 220 55 55 300 550 0\n")

	// Advance /proc/diskstats over 2 seconds:
	// - sda: +160 read sectors, +400 write sectors
	// - nvme0n1: +40 read sectors, +240 write sectors
	// - dm-1 (empty slaves): +0 read, +0 write
	// - loop0, zram0, dm-0 (has slave sda), sda1 (partition): huge increases that MUST be excluded!
	// Total eligible read sectors = 200 -> 200 * 512 / 2s = 51,200 bytes/s.
	// Total eligible write sectors = 640 -> 640 * 512 / 2s = 163,840 bytes/s.
	writeFixtureFile(t, filepath.Join(procRoot, "diskstats"), `
   8       0 sda 120 0 1160 55 240 0 2400 90 0 40 145
   8       1 sda1 110 0 99900 50 220 0 99800 80 0 35 130
 259       0 nvme0n1 60 0 540 12 80 0 840 20 0 10 32
   7       0 loop0 99 0 999999 5 0 0 0 0 0 1 1
 252       0 zram0 99 0 888888 5 99 0 888888 5 0 1 1
 253       0 dm-0 120 0 1160 55 240 0 2400 90 0 40 145
 253       1 dm-1 10 0 100 5 20 0 200 8 0 4 13
`)

	// Advance /proc/net/dev over 2 seconds:
	// - eth0: +2,400,000 rx, +1,600,000 tx
	// - ens4: +100,000 rx, +80,000 tx
	// - lo/docker0/veth9a1b/br-1234/virbr0: huge increases that MUST be excluded (AC-24)!
	// Total eligible rx_bps = 2,500,000 / 2 = 1,250,000 B/s; tx_bps = 1,680,000 / 2 = 840,000 B/s.
	writeFixtureFile(t, filepath.Join(procRoot, "net", "dev"), `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 1999999999 2000    0    0    0     0          0         0 1999999999 2000    0    0    0     0       0          0
docker0: 955555555 2000    0    0    0     0          0         0 844444444  2000    0    0    0     0       0          0
veth9a1b: 733333333 2000   0    0    0     0          0         0 622222222  2000    0    0    0     0       0          0
br-1234: 511111111 2000    0    0    0     0          0         0 511111111  2000    0    0    0     0       0          0
virbr0:  277777777 2000    0    0    0     0          0         0 266666666  2000    0    0    0     0       0          0
  eth0:1002400000  6000    0    0    0     0          0         0 501600000  5000    0    0    0     0       0          0
  ens4:  20100000   300    0    0    0     0          0         0  10080000   200    0    0    0     0       0          0
`)

	rt := collector.CollectRealtime()

	if math.Abs(rt.CPUPct-40.0) > 0.01 {
		t.Fatalf("CPUPct = %.2f, want 40.00", rt.CPUPct)
	}
	if rt.Load1 != 1.42 || rt.Load5 != 1.18 || rt.Load15 != 0.95 {
		t.Fatalf("unexpected load averages: %.2f %.2f %.2f", rt.Load1, rt.Load5, rt.Load15)
	}

	// MemUsed = (4194304 - 2097152) * 1024 = 2,147,483,648; MemTotal = 4,294,967,296.
	if rt.MemUsedBytes != 2_147_483_648 || rt.MemTotalBytes != 4_294_967_296 {
		t.Fatalf("unexpected memory bytes: used=%d total=%d", rt.MemUsedBytes, rt.MemTotalBytes)
	}
	// SwapUsed = (1048576 - 786432) * 1024 = 268,435,456; SwapTotal = 1,073,741,824.
	if rt.SwapUsedBytes != 268_435_456 || rt.SwapTotalBytes != 1_073_741_824 {
		t.Fatalf("unexpected swap bytes: used=%d total=%d", rt.SwapUsedBytes, rt.SwapTotalBytes)
	}

	// Disk totals deduplicated by st_dev (dev 10 = 12 GiB / 40 GiB, dev 20 = 20 GiB / 100 GiB -> 32 GiB / 140 GiB).
	wantDiskUsed := int64(32) * 1024 * 1024 * 1024
	wantDiskTotal := int64(140) * 1024 * 1024 * 1024
	if rt.DiskUsedBytes != wantDiskUsed || rt.DiskTotalBytes != wantDiskTotal {
		t.Fatalf("unexpected deduplicated disk totals: used=%d (want %d), total=%d (want %d)",
			rt.DiskUsedBytes, wantDiskUsed, rt.DiskTotalBytes, wantDiskTotal)
	}
	// Mounts list contains 3 real directory mounts (/, /mnt/data disk, /var/bind-root), excludes /etc/hosts & virtual FS.
	if len(rt.Disks) != 3 || rt.DisksTruncated {
		t.Fatalf("unexpected disks list (len=%d truncated=%v): %+v", len(rt.Disks), rt.DisksTruncated, rt.Disks)
	}
	if rt.Disks[0].Mountpoint != "/" || rt.Disks[0].FSType != "ext4" {
		t.Fatalf("expected '/' ext4 first, got %+v", rt.Disks[0])
	}

	if rt.DiskReadBPS != 51_200 || rt.DiskWriteBPS != 163_840 {
		t.Fatalf("unexpected disk I/O bps: read=%d write=%d", rt.DiskReadBPS, rt.DiskWriteBPS)
	}
	if rt.NetRxBPS != 1_250_000 || rt.NetTxBPS != 840_000 {
		t.Fatalf("unexpected network bps: rx=%d tx=%d", rt.NetRxBPS, rt.NetTxBPS)
	}
	if rt.NetRxTotalBytes != 1_022_500_000 || rt.NetTxTotalBytes != 511_680_000 {
		t.Fatalf("unexpected cumulative network bytes: rx=%d tx=%d", rt.NetRxTotalBytes, rt.NetTxTotalBytes)
	}
	if rt.TCPConns != 3 || rt.UDPConns != 2 {
		t.Fatalf("unexpected socket counts: tcp=%d udp=%d", rt.TCPConns, rt.UDPConns)
	}
	if rt.ProcessCount != 3 {
		t.Fatalf("ProcessCount = %d, want 3", rt.ProcessCount)
	}
	if rt.UptimeSeconds != 864210 {
		t.Fatalf("UptimeSeconds = %d, want 864210", rt.UptimeSeconds)
	}
}

func TestCollectorNATOnlyPrivateIPsAndOver64Mounts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	procRoot := filepath.Join(root, "proc")
	sysRoot := filepath.Join(root, "sys")
	etcRoot := filepath.Join(root, "etc")

	// ARM64 /proc/cpuinfo without "model name", plus 70 distinct block device mounts.
	writeFixtureFile(t, filepath.Join(procRoot, "cpuinfo"), `
processor	: 0
BogoMIPS	: 50.00
Features	: fp asimd evtstrm aes pmull sha1 sha2 crc32 atomics
CPU implementer	: 0x41
CPU architecture: 8
CPU variant	: 0x3
CPU part	: 0xd0c
CPU revision	: 1
`)
	var mountsBuilder strings.Builder
	mockStats := make(map[string]MountStat, 70)
	for i := 0; i < 70; i++ {
		mp := fmt.Sprintf("/zfs/pool/ds-%02d", i)
		if i == 0 {
			mp = "/"
		}
		fmt.Fprintf(&mountsBuilder, "/dev/zd%d %s zfs rw 0 0\n", i, mp)
		mockStats[mp] = MountStat{
			DevID:     uint64(100 + i),
			IsDir:     true,
			Blocks:    1000,
			Bfree:     400,
			BlockSize: 4096,
		}
	}
	writeFixtureFile(t, filepath.Join(procRoot, "mounts"), mountsBuilder.String())

	collector := NewCollector(CollectorOptions{
		ProcRoot: procRoot,
		SysRoot:  sysRoot,
		EtcRoot:  etcRoot,
		RunRoot:  filepath.Join(root, "run"),
		RootDir:  root,
		Arch:     "arm64",
		Statfs: func(mp string) (MountStat, error) {
			return mockStats[mp], nil
		},
		Interfaces: func() ([]InterfaceAddr, error) {
			return []InterfaceAddr{
				{
					Index: 2,
					Name:  "ens5",
					Flags: net.FlagUp,
					Addrs: []netip.Addr{
						netip.MustParseAddr("172.31.16.25"), // AWS 1:1 NAT private IPv4 -> must report null
						netip.MustParseAddr("fe80::4001:aff:fe00:1"),
					},
				},
			}, nil
		},
	})

	hello := collector.CollectHello()
	if hello.IPv4 != nil || hello.IPv6 != nil {
		t.Fatalf("expected nil IPv4 and IPv6 on private-only NAT NIC, got v4=%v v6=%v", hello.IPv4, hello.IPv6)
	}
	if hello.SystemInfo.CPUModel != "ARM Neoverse-N1" || hello.SystemInfo.Arch != "arm64" {
		t.Fatalf("unexpected ARM64 SystemInfo: %+v", hello.SystemInfo)
	}

	rt := collector.CollectRealtime()
	if !rt.DisksTruncated || len(rt.Disks) != protocol.MaxDisks {
		t.Fatalf("expected 64 truncated disks, got len=%d truncated=%v", len(rt.Disks), rt.DisksTruncated)
	}
	if rt.Disks[0].Mountpoint != "/" {
		t.Fatalf("expected '/' at index 0, got %q", rt.Disks[0].Mountpoint)
	}
	// Top-level totals must equal all 70 mounts (70 * 1000 * 4096 and 70 * 600 * 4096), not just 64!
	if rt.DiskTotalBytes != 70*1000*4096 || rt.DiskUsedBytes != 70*600*4096 {
		t.Fatalf("top-level disk totals truncated prematurely: used=%d total=%d", rt.DiskUsedBytes, rt.DiskTotalBytes)
	}
}
