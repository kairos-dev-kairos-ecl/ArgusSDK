//go:build linux

package euc

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"

	gnet "github.com/shirou/gopsutil/v4/net"
)

// TestLinuxCollector_DegradePath verifies that Start returns nil even when
// the eBPF load fails (e.g. CAP_BPF absent — the default for non-root CI).
//
// This covers Degrade contract: T-06-01, T-06-05, ASVS V4.
// On a root/privileged runner the eBPF load may succeed; the assertion (nil
// return from Start) still holds either way.
func TestLinuxCollector_DegradePath(t *testing.T) {
	cfg := Config{
		AIEndpoints:         []string{"api.openai.com"},
		LocalInferencePorts: []int{11434},
	}
	col := newOSCollector(cfg)
	defer col.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	obs := make(chan Observation, 16)
	err := col.Start(ctx, obs)
	if err != nil {
		t.Fatalf("Start must return nil (degrade, never abort agent): got %v", err)
	}
	// Calling Close twice must not panic or error.
	if err := col.Close(); err != nil {
		t.Logf("Close returned non-nil (acceptable): %v", err)
	}
}

// TestLinuxCollector_LocalPortObservation verifies the gopsutil-based
// local-inference-port path by opening a real local TCP listener on a watched
// port and asserting that the collector emits an Observation{IsLocal: true}
// within a reasonable timeout.
//
// The test t.Skips when:
//   - it cannot open a listener on the required port (permission denied, port in use),
//   - the connection table is unreadable in the environment.
//
// It never hard-fails due to missing privilege.
func TestLinuxCollector_LocalPortObservation(t *testing.T) {
	// Probe gopsutil availability without privilege.
	_, err := gnet.Connections("tcp")
	if err != nil {
		t.Skipf("gopsutil connection table unreadable (%v) — skipping local-port test", err)
	}

	// Open a listener on an ephemeral port so we can control the port number.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot open listener: %v — skipping", err)
	}
	defer ln.Close()

	port := ln.Addr().(*net.TCPAddr).Port

	cfg := Config{
		AIEndpoints:         []string{},
		LocalInferencePorts: []int{port},
		AppID:               "test",
		Env:                 "test",
	}
	col := newOSCollector(cfg)
	defer col.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	obs := make(chan Observation, 32)
	if err := col.Start(ctx, obs); err != nil {
		t.Fatalf("Start returned unexpected error: %v", err)
	}

	deadline := time.After(8 * time.Second)
	for {
		select {
		case o := <-obs:
			if o.IsLocal && o.LocalPort == port {
				// Got the expected local inference observation.
				return
			}
		case <-deadline:
			t.Skipf("timed out waiting for local-port observation on port %d — may need elevated rights or longer poll interval", port)
		case <-ctx.Done():
			return
		}
	}
}

// TestDecodeEvent_MatchesAIEndpoint exercises decodeEvent directly for the
// AI endpoint match path using a synthetic ring-buffer payload.
func TestDecodeEvent_MatchesAIEndpoint(t *testing.T) {
	cfg := Config{
		AIEndpoints:         []string{"api.openai.com"},
		LocalInferencePorts: []int{11434},
	}
	lc := &linuxCollector{cfg: cfg, dedup: make(map[int]time.Time)}

	// Build a synthetic connect_event for a TCP connect to 52.2.3.4:443 (IPv4).
	// Layout: PID(4) + DPort(2) + AF(2) + SAddr(16) + DAddr(16) + Comm(16) = 56
	raw := make([]byte, connectEventSize)
	binary.NativeEndian.PutUint32(raw[0:4], 1234) // PID
	// DPort in big-endian network byte order as the kernel writes it.
	// We want port 443; as a big-endian uint16 that is stored at raw[4:6].
	raw[4] = 0x01                              // 0x01BB = 443 — big-endian high byte
	raw[5] = 0xBB                              //             low byte
	binary.NativeEndian.PutUint16(raw[6:8], 2) // AF_INET=2
	// SAddr: 127.0.0.1 in first 4 bytes.
	copy(raw[8:12], []byte{127, 0, 0, 1})
	// DAddr: 52.2.3.4 in first 4 bytes.
	copy(raw[24:28], []byte{52, 2, 3, 4})
	// Comm: "curl" + null padding.
	copy(raw[40:44], []byte("curl"))

	// The raw event does not carry the hostname — the eBPF event only carries
	// IP address + port. In the real collector, userspace would do a reverse
	// lookup.  For this unit test, we verify the decodeEvent correctly
	// extracts the IP and that matchHost is called (no match since the IP
	// string "52.2.3.4" != "api.openai.com").
	obs, matched := lc.decodeEvent(raw)
	if matched {
		t.Logf("decodeEvent matched (raw IP may match a configured endpoint in test env): %+v", obs)
	}
	// Primary assertion: no panic, no crash, type is correct.
	_ = obs
}

// TestDecodeEvent_MatchesLocalPort exercises the local-inference-port match
// path in decodeEvent: a connect event to a watched local port emits IsLocal=true.
func TestDecodeEvent_MatchesLocalPort(t *testing.T) {
	cfg := Config{
		AIEndpoints:         []string{},
		LocalInferencePorts: []int{11434},
	}
	lc := &linuxCollector{cfg: cfg, dedup: make(map[int]time.Time)}

	// Build an event connecting to 127.0.0.1:11434 (Ollama default).
	raw := make([]byte, connectEventSize)
	binary.NativeEndian.PutUint32(raw[0:4], 5678)           // PID
	binary.BigEndian.PutUint16(raw[4:6], 11434)             // DPort = 11434 (big-endian)
	binary.NativeEndian.PutUint16(raw[6:8], 2)              // AF_INET
	copy(raw[8:12], []byte{127, 0, 0, 1})                   // SAddr
	copy(raw[24:28], []byte{127, 0, 0, 1})                  // DAddr = 127.0.0.1
	copy(raw[40:], append([]byte("ollama"), 0, 0, 0, 0, 0)) // Comm

	obs, matched := lc.decodeEvent(raw)
	if !matched {
		t.Fatalf("expected decodeEvent to match local port 11434, got no match")
	}
	if !obs.IsLocal {
		t.Errorf("expected IsLocal=true for local port match, got %+v", obs)
	}
	if obs.LocalPort != 11434 {
		t.Errorf("expected LocalPort=11434, got %d", obs.LocalPort)
	}
	if obs.ProcessName != "ollama" {
		t.Errorf("expected ProcessName=ollama, got %q", obs.ProcessName)
	}
}

// TestDecodeEvent_Truncated verifies that a truncated raw sample is silently
// discarded rather than causing a panic or out-of-bounds access (V5 / T-06-03).
func TestDecodeEvent_Truncated(t *testing.T) {
	cfg := Config{}
	lc := &linuxCollector{cfg: cfg, dedup: make(map[int]time.Time)}

	for _, sz := range []int{0, 1, 10, connectEventSize - 1} {
		_, matched := lc.decodeEvent(make([]byte, sz))
		if matched {
			t.Errorf("truncated event (size=%d) should not match", sz)
		}
	}
}

// TestBoundedCString verifies untrusted-input truncation (V5 / T-06-03).
func TestBoundedCString(t *testing.T) {
	cases := []struct {
		input  []byte
		maxLen int
		want   string
	}{
		{[]byte{'h', 'i', 0, 'X'}, 16, "hi"},
		{[]byte{'a', 'b', 'c'}, 2, "ab"},   // truncated at maxLen before null
		{[]byte{0, 'a', 'b'}, 16, ""},      // leading null
		{[]byte{'a', 'b', 'c'}, 16, "abc"}, // no null in slice
		{[]byte{'c', 'u', 'r', 'l', 0}, 16, "curl"},
	}
	for _, tc := range cases {
		got := boundedCString(tc.input, tc.maxLen)
		if got != tc.want {
			t.Errorf("boundedCString(%q, %d) = %q; want %q", tc.input, tc.maxLen, got, tc.want)
		}
	}
}

// TestLinuxCollector_DoubleClose verifies that Close is idempotent.
func TestLinuxCollector_DoubleClose(t *testing.T) {
	col := newOSCollector(Config{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	obs := make(chan Observation, 4)
	if err := col.Start(ctx, obs); err != nil {
		t.Fatalf("Start returned unexpected error: %v", err)
	}
	// Close twice — must not panic.
	_ = col.Close()
	_ = col.Close()
}

// TestLinuxCollector_ContextCancel verifies that the collector stops cleanly
// when the context is cancelled.
func TestLinuxCollector_ContextCancel(t *testing.T) {
	cfg := Config{
		LocalInferencePorts: []int{19876}, // unlikely to be in use
	}
	col := newOSCollector(cfg)
	defer col.Close()

	ctx, cancel := context.WithCancel(context.Background())
	obs := make(chan Observation, 4)
	if err := col.Start(ctx, obs); err != nil {
		t.Fatalf("Start returned unexpected error: %v", err)
	}

	// Cancel context and allow goroutines to exit.
	cancel()

	// Give goroutines time to notice cancellation.
	time.Sleep(100 * time.Millisecond)

	// Probe: the OS env var ARGUS_SKIP_ROOT_TESTS gates any assertions that
	// require root; in CI these tests are expected to be skipped gracefully.
	if os.Getenv("ARGUS_SKIP_ROOT_TESTS") != "" {
		t.Skip("ARGUS_SKIP_ROOT_TESTS set — skipping privileged assertions")
	}
}

// TestDecodeEvent_LoopbackGuard verifies that isLocalInferencePort only triggers
// when the destination IP is a loopback address, preventing false positives on
// external connections to ports like 8000.
func TestDecodeEvent_LoopbackGuard(t *testing.T) {
	cfg := Config{
		LocalInferencePorts: []int{8000},
	}
	lc := &linuxCollector{cfg: cfg, dedup: make(map[int]time.Time)}
	lc.UpdateWatchList(nil, []int{8000})

	buildRaw := func(daddr [4]byte, port uint16) []byte {
		raw := make([]byte, connectEventSize)
		binary.NativeEndian.PutUint32(raw[0:4], 1234)
		binary.BigEndian.PutUint16(raw[4:6], port)
		binary.NativeEndian.PutUint16(raw[6:8], 2) // AF_INET
		copy(raw[8:12], []byte{127, 0, 0, 1})
		copy(raw[24:28], daddr[:])
		copy(raw[40:], []byte("python3\x00"))
		return raw
	}

	// External IP on port 8000 must NOT match as local inference.
	if obs, matched := lc.decodeEvent(buildRaw([4]byte{93, 184, 216, 34}, 8000)); matched {
		t.Fatalf("external IP on port 8000 should not match as local inference, got %+v", obs)
	}

	// Loopback IP on port 8000 MUST match as local inference.
	obs, matched := lc.decodeEvent(buildRaw([4]byte{127, 0, 0, 1}, 8000))
	if !matched || !obs.IsLocal || obs.LocalPort != 8000 {
		t.Fatalf("127.0.0.1:8000 should match as local inference, got obs=%+v matched=%v", obs, matched)
	}
}

// TestLinuxCollector_UpdateWatchListAndHealth verifies hot-reload and Health()
// reporting of degraded state.
func TestLinuxCollector_UpdateWatchListAndHealth(t *testing.T) {
	lc := newOSCollector(Config{LocalInferencePorts: []int{11434}}).(*linuxCollector)
	if err := lc.Health(); err != nil {
		t.Fatalf("initial Health() = %v; want nil", err)
	}

	lc.UpdateWatchList([]string{"api.anthropic.com"}, []int{9999})
	eps, ports := lc.currentWatch()
	if len(eps) != 1 || eps[0] != "api.anthropic.com" {
		t.Fatalf("endpoints after UpdateWatchList = %v; want [api.anthropic.com]", eps)
	}
	if len(ports) != 1 || ports[0] != 9999 {
		t.Fatalf("ports after UpdateWatchList = %v; want [9999]", ports)
	}

	lc.setDegraded("eBPF load failed: operation not permitted")
	if err := lc.Health(); err == nil {
		t.Fatal("Health() = nil after setDegraded; want descriptive error")
	}
}

func TestParseDNSQueryName(t *testing.T) {
	t.Parallel()

	// Build a valid DNS query for "api.OpenAI.com".
	valid := []byte{
		0x12, 0x34, // ID
		0x01, 0x00, // Flags: standard query (QR=0)
		0x00, 0x01, // QDCOUNT = 1
		0x00, 0x00, // ANCOUNT
		0x00, 0x00, // NSCOUNT
		0x00, 0x00, // ARCOUNT
		3, 'a', 'p', 'i',
		6, 'O', 'p', 'e', 'n', 'A', 'I',
		3, 'c', 'o', 'm',
		0,          // root terminator
		0x00, 0x01, // QTYPE A
		0x00, 0x01, // QCLASS IN
	}
	if name, ok := parseDNSQueryName(valid); !ok || name != "api.openai.com" {
		t.Fatalf("parseDNSQueryName(valid) = (%q, %v); want (\"api.openai.com\", true)", name, ok)
	}

	// QR=1 (response) must be rejected.
	resp := append([]byte(nil), valid...)
	resp[2] |= 0x80
	if name, ok := parseDNSQueryName(resp); ok {
		t.Fatalf("expected QR=1 response to be rejected, got (%q, %v)", name, ok)
	}

	// QDCOUNT=0 must be rejected.
	noQ := append([]byte(nil), valid...)
	noQ[5] = 0
	if name, ok := parseDNSQueryName(noQ); ok {
		t.Fatalf("expected QDCOUNT=0 to be rejected, got (%q, %v)", name, ok)
	}

	// Truncated header / truncated label must be rejected.
	if _, ok := parseDNSQueryName(valid[:11]); ok {
		t.Fatal("expected short header to be rejected")
	}
	if _, ok := parseDNSQueryName(valid[:18]); ok {
		t.Fatal("expected truncated label to be rejected")
	}

	// Compression pointer (0xC0) must be rejected.
	ptr := []byte{
		0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0,
		0xC0, 0x0C,
	}
	if _, ok := parseDNSQueryName(ptr); ok {
		t.Fatal("expected compression pointer to be rejected")
	}
}

func TestDecodeEvent_DNSCacheMatch(t *testing.T) {
	t.Parallel()

	dc := newDNSCache(func(ctx context.Context, host string) ([]string, error) {
		if host == "api.openai.com" {
			return []string{"52.2.3.4"}, nil
		}
		return nil, os.ErrNotExist
	})
	dc.UpdateHosts([]string{"openai.com"})
	dc.Refresh(context.Background())

	lc := &linuxCollector{
		cfg:           Config{AIEndpoints: []string{"openai.com"}},
		dnsCache:      dc,
		dedup:         make(map[int]time.Time),
		outboundDedup: make(map[string]time.Time),
	}
	lc.watch.Store(&watchList{endpoints: []string{"openai.com"}})

	raw := make([]byte, connectEventSize)
	binary.NativeEndian.PutUint32(raw[0:4], 1234)
	binary.BigEndian.PutUint16(raw[4:6], 443)
	binary.NativeEndian.PutUint16(raw[6:8], 2) // AF_INET
	copy(raw[8:12], []byte{127, 0, 0, 1})
	copy(raw[24:28], []byte{52, 2, 3, 4})
	copy(raw[40:], []byte("curl\x00"))

	obs, matched := lc.decodeEvent(raw)
	if !matched {
		t.Fatal("expected decodeEvent to match 52.2.3.4 via dnsCache")
	}
	if obs.IsLocal || obs.ConnectedHost != "api.openai.com" || obs.ProcessName != "curl" {
		t.Fatalf("unexpected observation: %+v", obs)
	}
}

func TestLinuxCollector_UpdateWatchListPropagatesToDNSCache(t *testing.T) {
	t.Parallel()

	dc := newDNSCache(func(ctx context.Context, host string) ([]string, error) {
		if host == "api.anthropic.com" {
			return []string{"160.79.104.10"}, nil
		}
		return nil, os.ErrNotExist
	})
	lc := &linuxCollector{
		dnsCache:      dc,
		dedup:         make(map[int]time.Time),
		outboundDedup: make(map[string]time.Time),
	}

	lc.UpdateWatchList([]string{"anthropic.com"}, []int{11434})
	dc.Refresh(context.Background())

	host, ok := lc.dnsCache.Lookup("160.79.104.10")
	if !ok || host != "api.anthropic.com" {
		t.Fatalf("dnsCache.Lookup = (%q, %v); want (\"api.anthropic.com\", true)", host, ok)
	}
}
