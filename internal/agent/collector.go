package agent

import (
	"bufio"
	"cmp"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

// MountStat holds filesystem capacity and underlying device metadata returned by statfs + stat.
type MountStat struct {
	DevID     uint64
	IsDir     bool
	Blocks    uint64
	Bfree     uint64
	BlockSize uint64
}

// StatfsFunc abstracts syscall.Statfs + syscall.Stat for deterministic cross-platform unit testing.
type StatfsFunc func(mountpoint string) (MountStat, error)

// InterfaceAddr represents a single network interface and its assigned addresses.
type InterfaceAddr struct {
	Index int
	Name  string
	Flags net.Flags
	Addrs []netip.Addr
}

// InterfacesFunc abstracts net.Interfaces for deterministic dual-stack IP testing.
type InterfacesFunc func() ([]InterfaceAddr, error)

// CollectorOptions configures filesystem roots and OS hooks used by Collector.
type CollectorOptions struct {
	ProcRoot     string
	SysRoot      string
	EtcRoot      string
	RunRoot      string
	RootDir      string
	AgentVersion string
	Arch         string
	Statfs       StatfsFunc
	Interfaces   InterfacesFunc
	Now          func() time.Time
}

type cpuSample struct {
	total  uint64
	idle   uint64
	iowait uint64
}

type diskIOCounters struct {
	readSectors  uint64
	writeSectors uint64
}

type netDevCounters struct {
	rxBytes uint64
	txBytes uint64
}

// Collector reads Linux /proc, /sys, /etc/os-release, and network interfaces to produce
// sanitized HelloPayload and RealtimeMetrics snapshots without invoking external commands (AC-22, AC-24, AC-44).
type Collector struct {
	opts CollectorOptions

	mu          sync.Mutex
	hasCPU      bool
	prevCPU     cpuSample
	hasRateBase bool
	prevRateAt  time.Time
	prevDiskIO  map[string]diskIOCounters
	prevNetDev  map[string]netDevCounters
}

// Excluded virtual and read-only image filesystem types (docs/contracts/agent-ws-protocol.md §3.2).
var excludedFSTypes = map[string]struct{}{
	"tmpfs":       {},
	"devtmpfs":    {},
	"overlay":     {},
	"squashfs":    {},
	"proc":        {},
	"sysfs":       {},
	"cgroup":      {},
	"cgroup2":     {},
	"devpts":      {},
	"nsfs":        {},
	"autofs":      {},
	"efivarfs":    {},
	"tracefs":     {},
	"securityfs":  {},
	"pstore":      {},
	"bpf":         {},
	"ramfs":       {},
	"iso9660":     {},
	"udf":         {},
	"fuse.portal": {},
}

var (
	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	thisNetPrefix    = netip.MustParsePrefix("0.0.0.0/8")
	reservedEPrefix  = netip.MustParsePrefix("240.0.0.0/4")
	siteLocal6Prefix = netip.MustParsePrefix("fec0::/10")
)

// NewCollector initializes a Collector with production Linux defaults where omitted.
func NewCollector(opts CollectorOptions) *Collector {
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.SysRoot == "" {
		opts.SysRoot = "/sys"
	}
	if opts.EtcRoot == "" {
		opts.EtcRoot = "/etc"
	}
	if opts.RunRoot == "" {
		opts.RunRoot = "/run"
	}
	if opts.RootDir == "" {
		opts.RootDir = "/"
	}
	if opts.AgentVersion == "" {
		opts.AgentVersion = version.Version
	}
	if opts.Arch == "" {
		opts.Arch = runtime.GOARCH
	}
	if opts.Statfs == nil {
		opts.Statfs = defaultStatfs
	}
	if opts.Interfaces == nil {
		opts.Interfaces = defaultInterfaces
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Collector{opts: opts}
}

// Prime records an initial baseline snapshot of cumulative CPU, disk I/O, and network counters
// so the next CollectRealtime call computes accurate deltas over elapsed time.
func (c *Collector) Prime() {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.opts.Now()
	if cpu, err := readProcStatCPU(filepath.Join(c.opts.ProcRoot, "stat")); err == nil {
		c.prevCPU = cpu
		c.hasCPU = true
	}
	diskIO, diskErr := readBlockDiskstats(c.opts.ProcRoot, c.opts.SysRoot)
	netIO, _, _, netErr := readProcNetDev(filepath.Join(c.opts.ProcRoot, "net", "dev"))
	if diskErr == nil || netErr == nil {
		c.prevDiskIO = diskIO
		c.prevNetDev = netIO
		c.prevRateAt = now
		c.hasRateBase = true
	}
}

// CollectHello gathers static system metadata and public global unicast IPv4/IPv6 addresses (§3.1).
// Never reads or reports hostname (AC-40).
func (c *Collector) CollectHello() protocol.HelloPayload {
	ipv4, ipv6 := c.detectPublicIPs()
	cpuModel, cpuCores := readCPUInfo(filepath.Join(c.opts.ProcRoot, "cpuinfo"))
	if cpuCores < 1 {
		cpuCores = max(1, runtime.NumCPU())
	}

	raw := protocol.HelloPayload{
		AgentVersion: c.opts.AgentVersion,
		IPv4:         ipv4,
		IPv6:         ipv6,
		SystemInfo: protocol.SystemInfo{
			OSName:        readOSName(c.opts.EtcRoot),
			KernelVersion: readKernelVersion(c.opts.ProcRoot),
			Arch:          c.opts.Arch,
			CPUModel:      cpuModel,
			CPUCores:      cpuCores,
			VirtType:      detectVirtType(c.opts.ProcRoot, c.opts.SysRoot, c.opts.RunRoot, c.opts.RootDir),
		},
	}

	sanitized, _ := protocol.SanitizeHelloPayload(raw)
	return sanitized
}

// CollectInstantRealtime gathers instantaneous non-delta gauges (load, memory, swap, mounts,
// cumulative network byte totals, socket counts, process count, uptime) without advancing or
// overwriting the cumulative rate baselines primed by Prime(). Used for the immediate first
// realtime frame sent right after hello before the first 2-second sampling window elapses.
func (c *Collector) CollectInstantRealtime() protocol.RealtimeMetrics {
	var m protocol.RealtimeMetrics

	m.Load1, m.Load5, m.Load15 = readLoadAvg(filepath.Join(c.opts.ProcRoot, "loadavg"))
	m.MemUsedBytes, m.MemTotalBytes, m.SwapUsedBytes, m.SwapTotalBytes = readMemInfo(filepath.Join(c.opts.ProcRoot, "meminfo"))
	m.Disks, m.DisksTruncated, m.DiskUsedBytes, m.DiskTotalBytes = collectDiskMounts(
		filepath.Join(c.opts.ProcRoot, "mounts"),
		c.opts.Statfs,
	)
	if _, totalRx, totalTx, netErr := readProcNetDev(filepath.Join(c.opts.ProcRoot, "net", "dev")); netErr == nil {
		m.NetRxTotalBytes = clampUint64ToInt64(totalRx)
		m.NetTxTotalBytes = clampUint64ToInt64(totalTx)
	}
	m.TCPConns, m.UDPConns = readSocketCounts(filepath.Join(c.opts.ProcRoot, "net"))
	m.ProcessCount = readProcessCount(c.opts.ProcRoot)
	m.UptimeSeconds = readUptimeSeconds(filepath.Join(c.opts.ProcRoot, "uptime"))

	sanitized, _ := protocol.SanitizeRealtimeMetrics(m)
	return sanitized
}

// CollectRealtime samples all 2-second machine metrics defined in docs/contracts/agent-ws-protocol.md §3.2.
func (c *Collector) CollectRealtime() protocol.RealtimeMetrics {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.opts.Now()
	var m protocol.RealtimeMetrics

	// 1. CPU total usage percentage: (delta_total - delta_idle - delta_iowait) / delta_total * 100
	if currCPU, err := readProcStatCPU(filepath.Join(c.opts.ProcRoot, "stat")); err == nil {
		if c.hasCPU && currCPU.total > c.prevCPU.total {
			deltaTotal := currCPU.total - c.prevCPU.total
			var deltaIdle uint64
			if currCPU.idle >= c.prevCPU.idle {
				deltaIdle = currCPU.idle - c.prevCPU.idle
			}
			var deltaIowait uint64
			if currCPU.iowait >= c.prevCPU.iowait {
				deltaIowait = currCPU.iowait - c.prevCPU.iowait
			}
			idleSum := deltaIdle + deltaIowait
			if idleSum < deltaTotal {
				pct := float64(deltaTotal-idleSum) / float64(deltaTotal) * 100.0
				m.CPUPct = round2(clampPct(pct))
			}
		}
		c.prevCPU = currCPU
		c.hasCPU = true
	}

	// 2. Load average (1m, 5m, 15m)
	m.Load1, m.Load5, m.Load15 = readLoadAvg(filepath.Join(c.opts.ProcRoot, "loadavg"))

	// 3. Memory and Swap (bytes)
	m.MemUsedBytes, m.MemTotalBytes, m.SwapUsedBytes, m.SwapTotalBytes = readMemInfo(filepath.Join(c.opts.ProcRoot, "meminfo"))

	// 4. Mountpoint capacities and st_dev-deduplicated machine disk totals (computed prior to 64-item truncation)
	m.Disks, m.DisksTruncated, m.DiskUsedBytes, m.DiskTotalBytes = collectDiskMounts(
		filepath.Join(c.opts.ProcRoot, "mounts"),
		c.opts.Statfs,
	)

	// 5. Disk I/O rates and Network rates / cumulative totals
	var dtSec float64
	if c.hasRateBase {
		dtSec = now.Sub(c.prevRateAt).Seconds()
	}

	currDiskIO, diskErr := readBlockDiskstats(c.opts.ProcRoot, c.opts.SysRoot)
	if diskErr == nil && c.hasRateBase && dtSec > 0 && len(c.prevDiskIO) > 0 {
		var deltaReadSectors, deltaWriteSectors uint64
		for dev, curr := range currDiskIO {
			prev, ok := c.prevDiskIO[dev]
			if !ok {
				continue
			}
			if curr.readSectors >= prev.readSectors {
				deltaReadSectors += curr.readSectors - prev.readSectors
			}
			if curr.writeSectors >= prev.writeSectors {
				deltaWriteSectors += curr.writeSectors - prev.writeSectors
			}
		}
		m.DiskReadBPS = roundNonNegInt64(float64(deltaReadSectors) * 512.0 / dtSec)
		m.DiskWriteBPS = roundNonNegInt64(float64(deltaWriteSectors) * 512.0 / dtSec)
	}

	currNetDev, totalRx, totalTx, netErr := readProcNetDev(filepath.Join(c.opts.ProcRoot, "net", "dev"))
	if netErr == nil {
		m.NetRxTotalBytes = clampUint64ToInt64(totalRx)
		m.NetTxTotalBytes = clampUint64ToInt64(totalTx)
		if c.hasRateBase && dtSec > 0 && len(c.prevNetDev) > 0 {
			var deltaRx, deltaTx uint64
			for iface, curr := range currNetDev {
				prev, ok := c.prevNetDev[iface]
				if !ok {
					continue
				}
				if curr.rxBytes >= prev.rxBytes {
					deltaRx += curr.rxBytes - prev.rxBytes
				}
				if curr.txBytes >= prev.txBytes {
					deltaTx += curr.txBytes - prev.txBytes
				}
			}
			m.NetRxBPS = roundNonNegInt64(float64(deltaRx) / dtSec)
			m.NetTxBPS = roundNonNegInt64(float64(deltaTx) / dtSec)
		}
	}

	if diskErr == nil {
		c.prevDiskIO = currDiskIO
	}
	if netErr == nil {
		c.prevNetDev = currNetDev
	}
	if diskErr == nil || netErr == nil {
		c.prevRateAt = now
		c.hasRateBase = true
	}

	// 6. TCP and UDP socket counts
	m.TCPConns, m.UDPConns = readSocketCounts(filepath.Join(c.opts.ProcRoot, "net"))

	// 7. Process count (/proc/<pid>)
	m.ProcessCount = readProcessCount(c.opts.ProcRoot)

	// 8. Uptime seconds
	m.UptimeSeconds = readUptimeSeconds(filepath.Join(c.opts.ProcRoot, "uptime"))

	sanitized, _ := protocol.SanitizeRealtimeMetrics(m)
	return sanitized
}

func (c *Collector) detectPublicIPs() (*string, *string) {
	ifaces, err := c.opts.Interfaces()
	if err != nil || len(ifaces) == 0 {
		return nil, nil
	}

	sorted := slices.Clone(ifaces)
	slices.SortStableFunc(sorted, func(a, b InterfaceAddr) int {
		if c := cmp.Compare(a.Index, b.Index); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})

	var foundV4, foundV6 *string
	for _, iface := range sorted {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		for _, rawAddr := range iface.Addrs {
			addr := rawAddr.Unmap()
			if !IsPublicGlobalUnicast(addr) {
				continue
			}
			if addr.Is4() && foundV4 == nil {
				s := addr.String()
				foundV4 = &s
			} else if addr.Is6() && foundV6 == nil {
				s := addr.String()
				foundV6 = &s
			}
			if foundV4 != nil && foundV6 != nil {
				return foundV4, foundV6
			}
		}
	}
	return foundV4, foundV6
}

// IsPublicGlobalUnicast reports whether addr is a public global unicast IPv4 or IPv6 address,
// excluding loopback, link-local, RFC 1918 private IPv4, CGNAT 100.64.0.0/10, multicast/reserved,
// and IPv6 ULA fc00::/7 (docs/contracts/agent-ws-protocol.md §3.1).
func IsPublicGlobalUnicast(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false
	}
	if addr.Is4() {
		if cgnatPrefix.Contains(addr) || thisNetPrefix.Contains(addr) || reservedEPrefix.Contains(addr) {
			return false
		}
		return true
	}
	if siteLocal6Prefix.Contains(addr) {
		return false
	}
	return true
}

// isExcludedNetDev implements the strict /proc/net/dev interface exclusion list from AC-24 and §3.2:
// lo, docker*, veth*, br-*, virbr*.
func isExcludedNetDev(name string) bool {
	return name == "lo" ||
		strings.HasPrefix(name, "docker") ||
		strings.HasPrefix(name, "veth") ||
		strings.HasPrefix(name, "br-") ||
		strings.HasPrefix(name, "virbr")
}

// isVirtualInterface excludes virtual bridge/container/loopback interfaces when scanning public IPs for hello.
func isVirtualInterface(name string) bool {
	return isExcludedNetDev(name) ||
		strings.HasPrefix(name, "cni") ||
		strings.HasPrefix(name, "flannel") ||
		strings.HasPrefix(name, "cali") ||
		strings.HasPrefix(name, "podman") ||
		strings.HasPrefix(name, "dummy")
}

func defaultInterfaces() ([]InterfaceAddr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]InterfaceAddr, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		parsed := make([]netip.Addr, 0, len(addrs))
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			if addr, ok := netip.AddrFromSlice(ip); ok {
				parsed = append(parsed, addr.Unmap())
			}
		}
		out = append(out, InterfaceAddr{
			Index: iface.Index,
			Name:  iface.Name,
			Flags: iface.Flags,
			Addrs: parsed,
		})
	}
	return out, nil
}

func readProcStatCPU(path string) (cpuSample, error) {
	f, err := os.Open(path)
	if err != nil {
		return cpuSample{}, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		// Need at least "cpu", user, nice, system, idle.
		if len(fields) < 5 {
			return cpuSample{}, io.ErrUnexpectedEOF
		}
		// Sum up to the first 8 CPU fields (user, nice, system, idle, iowait, irq, softirq, steal).
		// Linux /proc/stat already includes guest in user and guest_nice in nice.
		limit := min(len(fields)-1, 8)
		var vals [8]uint64
		var total uint64
		for i := 0; i < limit; i++ {
			v, err := strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				return cpuSample{}, err
			}
			vals[i] = v
			total += v
		}
		return cpuSample{
			total:  total,
			idle:   vals[3],
			iowait: vals[4],
		}, nil
	}
	if err := scanner.Err(); err != nil {
		return cpuSample{}, err
	}
	return cpuSample{}, io.ErrUnexpectedEOF
}

func readLoadAvg(path string) (float64, float64, float64) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 3 {
		return 0, 0, 0
	}
	l1, _ := strconv.ParseFloat(fields[0], 64)
	l5, _ := strconv.ParseFloat(fields[1], 64)
	l15, _ := strconv.ParseFloat(fields[2], 64)
	return l1, l5, l15
}

func readMemInfo(path string) (memUsed, memTotal, swapUsed, swapTotal int64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, 0
	}
	defer f.Close()

	var (
		totalKB     uint64
		availKB     uint64
		hasAvail    bool
		freeKB      uint64
		buffersKB   uint64
		cachedKB    uint64
		sreclaimKB  uint64
		shmemKB     uint64
		swapTotalKB uint64
		swapFreeKB  uint64
	)

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "MemTotal":
			totalKB = val
		case "MemAvailable":
			availKB = val
			hasAvail = true
		case "MemFree":
			freeKB = val
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		case "SReclaimable":
			sreclaimKB = val
		case "Shmem":
			shmemKB = val
		case "SwapTotal":
			swapTotalKB = val
		case "SwapFree":
			swapFreeKB = val
		}
	}

	if !hasAvail {
		reclaimable := freeKB + buffersKB + cachedKB + sreclaimKB
		if reclaimable > shmemKB {
			availKB = reclaimable - shmemKB
		}
	}

	memTotal = clampUint64ToInt64(totalKB * 1024)
	if totalKB > availKB {
		memUsed = clampUint64ToInt64((totalKB - availKB) * 1024)
	}
	swapTotal = clampUint64ToInt64(swapTotalKB * 1024)
	if swapTotalKB > swapFreeKB {
		swapUsed = clampUint64ToInt64((swapTotalKB - swapFreeKB) * 1024)
	}
	return memUsed, memTotal, swapUsed, swapTotal
}

type rawMountEntry struct {
	mountpoint string
	fsType     string
}

func collectDiskMounts(mountsPath string, statfsFn StatfsFunc) ([]protocol.DiskMountUsage, bool, int64, int64) {
	f, err := os.Open(mountsPath)
	if err != nil {
		return []protocol.DiskMountUsage{}, false, 0, 0
	}
	defer f.Close()

	// Preserve /proc/mounts appearance order while letting later active overmounts at the same
	// mountpoint (e.g. /dev/sda1 over early boot rootfs at "/") replace the earlier entry.
	var order []string
	byMountpoint := make(map[string]rawMountEntry)

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		mp := unescapeMountField(fields[1])
		fsType := fields[2]
		if mp == "" {
			continue
		}
		if _, exists := byMountpoint[mp]; !exists {
			order = append(order, mp)
		}
		byMountpoint[mp] = rawMountEntry{
			mountpoint: mp,
			fsType:     fsType,
		}
	}

	seenDevs := make(map[uint64]struct{})
	var totalUsed uint64
	var totalSize uint64
	disks := make([]protocol.DiskMountUsage, 0, len(order))

	for _, mp := range order {
		entry := byMountpoint[mp]
		if _, excluded := excludedFSTypes[entry.fsType]; excluded {
			continue
		}
		st, err := statfsFn(entry.mountpoint)
		if err != nil || !st.IsDir || st.Blocks == 0 || st.BlockSize == 0 {
			continue
		}

		sizeBytes := st.Blocks * st.BlockSize
		var usedBlocks uint64
		if st.Blocks > st.Bfree {
			usedBlocks = st.Blocks - st.Bfree
		}
		usedBytes := usedBlocks * st.BlockSize

		if _, seen := seenDevs[st.DevID]; !seen {
			seenDevs[st.DevID] = struct{}{}
			totalUsed += usedBytes
			totalSize += sizeBytes
		}

		disks = append(disks, protocol.DiskMountUsage{
			Mountpoint: entry.mountpoint,
			FSType:     entry.fsType,
			UsedBytes:  clampUint64ToInt64(usedBytes),
			TotalBytes: clampUint64ToInt64(sizeBytes),
		})
	}

	// Place "/" first even when <= 64 mounts; SanitizeAndTruncateDisks enforces full priority sort when > 64.
	slices.SortStableFunc(disks, func(a, b protocol.DiskMountUsage) int {
		aRoot := a.Mountpoint == "/"
		bRoot := b.Mountpoint == "/"
		if aRoot != bRoot {
			if aRoot {
				return -1
			}
			return 1
		}
		return 0
	})

	sanitizedDisks, truncated, _ := protocol.SanitizeAndTruncateDisks(disks, false)
	return sanitizedDisks, truncated, clampUint64ToInt64(totalUsed), clampUint64ToInt64(totalSize)
}

func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return replacer.Replace(s)
}

func readBlockDiskstats(procRoot, sysRoot string) (map[string]diskIOCounters, error) {
	blockDir := filepath.Join(sysRoot, "block")
	entries, err := os.ReadDir(blockDir)
	if err != nil {
		return nil, err
	}

	eligible := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if isExcludedBlockDevice(name) {
			continue
		}
		// Exclude upper mapped devices (e.g. dm-*, md*) whose slaves/ directory is non-empty
		// so we do not double-count I/O alongside underlying physical block devices (§3.2).
		slavesDir := filepath.Join(blockDir, name, "slaves")
		if slaves, err := os.ReadDir(slavesDir); err == nil && len(slaves) > 0 {
			continue
		}
		eligible[name] = struct{}{}
	}

	f, err := os.Open(filepath.Join(procRoot, "diskstats"))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]diskIOCounters, len(eligible))
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		// major minor name rd_ios rd_merges rd_sectors rd_ticks wr_ios wr_merges wr_sectors ...
		if len(fields) < 10 {
			continue
		}
		dev := fields[2]
		if _, ok := eligible[dev]; !ok {
			continue
		}
		readSectors, err1 := strconv.ParseUint(fields[5], 10, 64)
		writeSectors, err2 := strconv.ParseUint(fields[9], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[dev] = diskIOCounters{
			readSectors:  readSectors,
			writeSectors: writeSectors,
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func isExcludedBlockDevice(name string) bool {
	return strings.HasPrefix(name, "loop") ||
		strings.HasPrefix(name, "ram") ||
		strings.HasPrefix(name, "zram") ||
		strings.HasPrefix(name, "sr") ||
		strings.HasPrefix(name, "fd")
}

func readProcNetDev(path string) (map[string]netDevCounters, uint64, uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	defer f.Close()

	counters := make(map[string]netDevCounters)
	var totalRx, totalTx uint64

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		rawIface, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		iface := strings.TrimSpace(rawIface)
		if iface == "" || isExcludedNetDev(iface) {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		counters[iface] = netDevCounters{
			rxBytes: rx,
			txBytes: tx,
		}
		totalRx += rx
		totalTx += tx
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, 0, err
	}
	return counters, totalRx, totalTx, nil
}

func readSocketCounts(procNetDir string) (tcpConns, udpConns int) {
	tcp4, okT4 := countProcNetSocketLines(filepath.Join(procNetDir, "tcp"))
	tcp6, okT6 := countProcNetSocketLines(filepath.Join(procNetDir, "tcp6"))
	udp4, okU4 := countProcNetSocketLines(filepath.Join(procNetDir, "udp"))
	udp6, okU6 := countProcNetSocketLines(filepath.Join(procNetDir, "udp6"))

	if okT4 || okT6 {
		tcpConns = tcp4 + tcp6
	}
	if okU4 || okU6 {
		udpConns = udp4 + udp6
	}
	return tcpConns, udpConns
}

func countProcNetSocketLines(path string) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	// Skip the header row ("sl local_address rem_address ...").
	if !scanner.Scan() {
		return 0, true
	}
	count := 0
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) != "" {
			count++
		}
	}
	return count, true
}

func readProcessCount(procRoot string) int {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() && isAllASCIIDigits(entry.Name()) {
			count++
		}
	}
	return count
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func readUptimeSeconds(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || sec < 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	return int64(sec)
}

func readOSName(etcRoot string) string {
	candidates := []string{
		filepath.Join(etcRoot, "os-release"),
		"/usr/lib/os-release",
	}
	for _, p := range candidates {
		if name := parseOSRelease(p); name != "" {
			return name
		}
	}
	return runtime.GOOS
}

func parseOSRelease(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var pretty, name, ver string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val := strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "PRETTY_NAME":
			pretty = val
		case "NAME":
			name = val
		case "VERSION":
			ver = val
		}
	}
	if pretty != "" {
		return pretty
	}
	if name != "" && ver != "" {
		return name + " " + ver
	}
	return name
}

func readKernelVersion(procRoot string) string {
	if raw, err := os.ReadFile(filepath.Join(procRoot, "sys", "kernel", "osrelease")); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			return v
		}
	}
	if raw, err := os.ReadFile(filepath.Join(procRoot, "version")); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 3 && strings.EqualFold(fields[0], "Linux") && strings.EqualFold(fields[1], "version") {
			return fields[2]
		}
	}
	return protocol.FallbackUnknown
}

func readCPUInfo(path string) (string, int) {
	f, err := os.Open(path)
	if err != nil {
		return protocol.FallbackUnknown, 0
	}
	defer f.Close()

	var (
		modelName   string
		modelField  string
		hardware    string
		processorS  string
		implementer string
		cpuPart     string
		cores       int
	)

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		k, v, ok := strings.Cut(scanner.Text(), ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "processor":
			cores++
			if val != "" && !isAllASCIIDigits(val) && processorS == "" {
				processorS = val
			}
		case "model name":
			if modelName == "" && val != "" {
				modelName = val
			}
		case "model":
			if modelField == "" && val != "" && !isAllASCIIDigits(val) {
				modelField = val
			}
		case "hardware":
			if hardware == "" && val != "" {
				hardware = val
			}
		case "cpu implementer":
			if implementer == "" && val != "" {
				implementer = strings.ToLower(val)
			}
		case "cpu part":
			if cpuPart == "" && val != "" {
				cpuPart = strings.ToLower(val)
			}
		}
	}

	for _, candidate := range []string{modelName, modelField, hardware, processorS} {
		if candidate != "" {
			return collapseSpaces(candidate), cores
		}
	}
	if armName := lookupARMCPUPart(implementer, cpuPart); armName != "" {
		return armName, cores
	}
	return protocol.FallbackUnknown, cores
}

func lookupARMCPUPart(implementer, part string) string {
	if implementer == "" && part == "" {
		return ""
	}
	switch implementer {
	case "0x41":
		switch part {
		case "0xd0c":
			return "ARM Neoverse-N1"
		case "0xd40":
			return "ARM Neoverse-V1"
		case "0xd49":
			return "ARM Neoverse-N2"
		case "0xd4f":
			return "ARM Neoverse-V2"
		case "0xd08":
			return "ARM Cortex-A72"
		case "0xd0a":
			return "ARM Cortex-A75"
		case "0xd0b":
			return "ARM Cortex-A76"
		}
		return "ARM64 Processor"
	case "0x61":
		return "Apple ARM64"
	case "0xc0":
		return "Ampere Altra ARM64"
	}
	return "ARM64 (" + implementer + ":" + part + ")"
}

func detectVirtType(procRoot, sysRoot, runRoot, rootDir string) string {
	// 1. Check systemd container marker and well-known container sentinel files.
	if raw, err := os.ReadFile(filepath.Join(runRoot, "systemd", "container")); err == nil {
		if v := strings.ToLower(strings.TrimSpace(string(raw))); v != "" {
			return v
		}
	}
	if fileExists(filepath.Join(rootDir, ".dockerenv")) {
		return "docker"
	}
	if fileExists(filepath.Join(runRoot, ".containerenv")) {
		return "podman"
	}
	if fileExists(filepath.Join(procRoot, "vz")) && !fileExists(filepath.Join(procRoot, "bc")) {
		return "openvz"
	}
	if raw, err := os.ReadFile(filepath.Join(procRoot, "1", "cgroup")); err == nil {
		lower := strings.ToLower(string(raw))
		switch {
		case strings.Contains(lower, "lxc"):
			return "lxc"
		case strings.Contains(lower, "docker"):
			return "docker"
		case strings.Contains(lower, "kubepods"):
			return "container"
		}
	}

	// 2. Check /sys/hypervisor/type and DMI vendor/product tables.
	if raw, err := os.ReadFile(filepath.Join(sysRoot, "hypervisor", "type")); err == nil {
		if v := strings.ToLower(strings.TrimSpace(string(raw))); v != "" && v != "none" {
			return v
		}
	}

	dmiFiles := []string{"product_name", "sys_vendor", "board_vendor", "bios_vendor", "chassis_vendor"}
	hasDMI := false
	var dmiBuilder strings.Builder
	for _, name := range dmiFiles {
		if raw, err := os.ReadFile(filepath.Join(sysRoot, "class", "dmi", "id", name)); err == nil {
			if s := strings.TrimSpace(string(raw)); s != "" {
				hasDMI = true
				dmiBuilder.WriteString(strings.ToLower(s))
				dmiBuilder.WriteByte('\n')
			}
		}
	}
	dmiText := dmiBuilder.String()
	switch {
	case strings.Contains(dmiText, "kvm"),
		strings.Contains(dmiText, "qemu"),
		strings.Contains(dmiText, "bochs"),
		strings.Contains(dmiText, "amazon ec2"),
		strings.Contains(dmiText, "google compute engine"),
		strings.Contains(dmiText, "alibaba cloud"),
		strings.Contains(dmiText, "digitalocean"),
		strings.Contains(dmiText, "hetzner"),
		strings.Contains(dmiText, "vultr"),
		strings.Contains(dmiText, "linode"),
		strings.Contains(dmiText, "openstack"):
		return "kvm"
	case strings.Contains(dmiText, "vmware"):
		return "vmware"
	case strings.Contains(dmiText, "virtualbox"), strings.Contains(dmiText, "innotek"):
		return "virtualbox"
	case strings.Contains(dmiText, "microsoft"), strings.Contains(dmiText, "hyper-v"):
		return "microsoft"
	case strings.Contains(dmiText, "xen"):
		return "xen"
	case strings.Contains(dmiText, "parallels"):
		return "parallels"
	case strings.Contains(dmiText, "bhyve"):
		return "bhyve"
	case strings.Contains(dmiText, "apple virtualization"):
		return "apple"
	}

	// 3. Check CPU hypervisor flag in /proc/cpuinfo.
	hasHypervisorFlag := false
	if raw, err := os.ReadFile(filepath.Join(procRoot, "cpuinfo")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(k))
			if key == "flags" || key == "features" {
				for _, tok := range strings.Fields(v) {
					if tok == "hypervisor" {
						hasHypervisorFlag = true
						break
					}
				}
			}
		}
	}

	if hasDMI && !hasHypervisorFlag {
		return "dedicated"
	}
	return protocol.FallbackUnknown
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func roundNonNegInt64(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(v))
}

func clampUint64ToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}
