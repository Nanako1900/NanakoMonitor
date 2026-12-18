package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	icmpPayloadLen = 56 // same as ping(8)

	icmpv4EchoRequest = 8
	icmpv4EchoReply   = 0
	icmpv6EchoRequest = 128
	icmpv6EchoReply   = 129
)

// newNetProbe returns a probe that resolves the target address, caching the result for dnsRefreshPeriod,
// and then sends one ICMP echo or opens one TCP connection. DNS time is not part of the reported latency,
// but a failed lookup is a failed probe (agent-ws-protocol.md §3.4).
func newNetProbe() probeFunc {
	var mu sync.Mutex
	var cached netip.Addr
	var expires time.Time

	resolve := func(ctx context.Context, address string) (netip.Addr, error) {
		if ip, err := netip.ParseAddr(address); err == nil {
			return ip.Unmap(), nil
		}
		mu.Lock()
		ip, fresh := cached, time.Now().Before(expires)
		mu.Unlock()
		if fresh {
			return ip, nil
		}
		// The resolver already orders addresses by what this host can reach (RFC 6724).
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", address)
		if err != nil {
			return netip.Addr{}, err
		}
		if len(ips) == 0 {
			return netip.Addr{}, fmt.Errorf("no address for %s", address)
		}
		mu.Lock()
		defer mu.Unlock()
		cached, expires = ips[0].Unmap(), time.Now().Add(dnsRefreshPeriod)
		return cached, nil
	}

	return func(ctx context.Context, t protocol.PingTarget) (time.Duration, error) {
		ip, err := resolve(ctx, t.Address)
		if err != nil {
			return 0, err
		}
		if t.Type == protocol.ProbeTypeTCP {
			return probeTCP(ctx, netip.AddrPortFrom(ip, uint16(*t.Port)))
		}
		return probeICMP(ctx, ip)
	}
}

// probeTCP measures connection setup time and closes the connection without sending any data.
func probeTCP(ctx context.Context, addr netip.AddrPort) (time.Duration, error) {
	var d net.Dialer
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", addr.String())
	if err != nil {
		return 0, err
	}
	rtt := time.Since(start)
	_ = conn.Close()
	return rtt, nil
}

// probeICMP sends one echo request on its own raw socket and waits for the matching reply. The socket is
// connected, so the kernel only delivers ICMP packets coming from ip.
func probeICMP(ctx context.Context, ip netip.Addr) (time.Duration, error) {
	network, request, reply := "ip4:icmp", byte(icmpv4EchoRequest), byte(icmpv4EchoReply)
	if ip.Is6() {
		network, request, reply = "ip6:ipv6-icmp", icmpv6EchoRequest, icmpv6EchoReply
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, network, ip.String())
	if err != nil {
		if isSocketPermissionError(err) {
			return 0, errProbeNotPermitted
		}
		return 0, err
	}
	defer func() { _ = c.Close() }()
	conn := c.(*net.IPConn)
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	packet := echoRequest(request, rand.Uint32(), rand.Uint64())
	want := packet[4:] // identifier, sequence and payload come back unchanged
	buf := make([]byte, 1500)
	start := time.Now()
	if _, err := conn.Write(packet); err != nil {
		return 0, err
	}
	for {
		// ReadFrom, unlike Read, strips the IPv4 header.
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			return 0, err
		}
		if n >= 8 && buf[0] == reply && bytes.Equal(buf[4:n], want) {
			return time.Since(start), nil
		}
	}
}

// isSocketPermissionError reports whether err means the process may not open the socket at all, as opposed
// to a firewall rejecting the packet.
func isSocketPermissionError(err error) bool {
	var sysErr *os.SyscallError
	return errors.As(err, &sysErr) && sysErr.Syscall == "socket" && errors.Is(err, fs.ErrPermission)
}

// echoRequest builds an ICMP echo request. The random identifier, sequence and payload prefix tell this
// probe's reply apart from those of every other ping on the machine.
func echoRequest(typ byte, idSeq uint32, nonce uint64) []byte {
	b := make([]byte, 8+icmpPayloadLen)
	b[0] = typ
	binary.BigEndian.PutUint32(b[4:], idSeq)
	binary.BigEndian.PutUint64(b[8:], nonce)
	if typ == icmpv4EchoRequest { // the kernel fills in the ICMPv6 checksum
		binary.BigEndian.PutUint16(b[2:], internetChecksum(b))
	}
	return b
}

// internetChecksum implements RFC 1071 for an even-length packet.
func internetChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}
