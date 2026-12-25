package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kairos-dev-kairos-ecl/ArgusSDK/internal/buffer"
	"github.com/kairos-dev-kairos-ecl/ArgusSDK/pkg/signal"
	"go.uber.org/zap"
)

func e2eBaseConfig(t *testing.T, outputs []OutputConfig) *Config {
	t.Helper()
	return &Config{
		Agent: AgentConfig{
			GroupID:      "e2e-group",
			InstanceName: "e2e-host",
			Mode:         "local",
		},
		Auth: AuthConfig{
			InstanceID: "e2e-instance",
		},
		Ingest: IngestConfig{
			EUC: EUCConfig{
				LocalInferencePorts: []int{11434},
			},
		},
		Buffer: buffer.Config{
			Dir:           t.TempDir(),
			MaxSizeMB:     16,
			FlushInterval: 50 * time.Millisecond,
			BackoffBase:   20 * time.Millisecond,
			BackoffMax:    100 * time.Millisecond,
			BackoffJitter: 10 * time.Millisecond,
		},
		Outputs:       outputs,
		Observability: ObservabilityConfig{Disabled: true},
	}
}

func e2eSampleSignals() signal.Batch {
	now := time.Now().UTC()
	ctxDNS, _ := json.Marshal(map[string]interface{}{
		"connected_host": "api.anthropic.com",
		"is_local":       false,
		"process_name":   "claude.exe",
	})
	ctxMCP, _ := json.Marshal(map[string]interface{}{
		"mcp.method.name":  "tools/call",
		"gen_ai.tool.name": "get-weather",
	})
	return signal.Batch{
		AppID: "e2e-app",
		Env:   "prod",
		Signals: []signal.Signal{
			{
				SignalID:    "sig-euc-1",
				Layer:       signal.L9APIGateway,
				Category:    "euc.ai_access",
				Severity:    signal.SeverityInfo,
				Timestamp:   now,
				ContextJSON: ctxDNS,
			},
			{
				SignalID:    "sig-mcp-1",
				TraceID:     "trace-mcp-1",
				SpanID:      "span-mcp-1",
				Layer:       signal.L8Agents,
				Category:    "mcp.tools/call",
				Severity:    signal.SeverityInfo,
				Timestamp:   now,
				ContextJSON: ctxMCP,
			},
		},
	}
}

func TestAgentE2E_SplunkHEC(t *testing.T) {
	var mu sync.Mutex
	var bodies []string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services/collector/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/services/collector/event" {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// Note: splunk.Connect builds its own TLS 1.3 client using system/CA roots,
	// so we use a plain HTTP httptest.Server for end-to-end local testing.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services/collector/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/services/collector/event" {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer httpSrv.Close()

	cfg := e2eBaseConfig(t, []OutputConfig{
		{
			Name:     "splunk-out",
			Type:     "splunk_hec",
			Endpoint: httpSrv.URL,
			OCSF:     true,
			Auth:     map[string]string{"token": "splunk-test-token"},
		},
	})

	a, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = a.Stop() }()

	a.ingestCh <- e2eSampleSignals()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	joined := strings.Join(bodies, "\n")
	mu.Unlock()

	if !strings.Contains(joined, `"class_uid":4003`) {
		t.Fatalf("expected OCSF 4003 DNS Activity in Splunk payload, got: %s", joined)
	}
	if !strings.Contains(joined, `"api.anthropic.com"`) || !strings.Contains(joined, `"claude.exe"`) {
		t.Fatalf("expected EUC hostname and process in Splunk payload, got: %s", joined)
	}
	if !strings.Contains(joined, `"class_uid":6003`) || !strings.Contains(joined, `"mcp.tools/call"`) {
		t.Fatalf("expected OCSF 6003 MCP event in Splunk payload, got: %s", joined)
	}
}

func TestAgentE2E_Elastic(t *testing.T) {
	var mu sync.Mutex
	var bodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cluster_name":"e2e-es"}`))
		case "/_bulk":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"took":1,"errors":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := e2eBaseConfig(t, []OutputConfig{
		{
			Name:     "elastic-out",
			Type:     "elastic",
			Endpoint: srv.URL,
			OCSF:     true,
			Auth:     map[string]string{"api_key": "id:secret"},
		},
	})

	a, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = a.Stop() }()

	a.ingestCh <- e2eSampleSignals()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	joined := strings.Join(bodies, "\n")
	mu.Unlock()

	if !strings.Contains(joined, `"dns.question.name":"api.anthropic.com"`) {
		t.Fatalf("expected dns.question.name in Elastic bulk doc, got: %s", joined)
	}
	if !strings.Contains(joined, `"process.name":"claude.exe"`) {
		t.Fatalf("expected process.name in Elastic bulk doc, got: %s", joined)
	}
}

func TestAgentE2E_Syslog(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	var mu sync.Mutex
	var lines []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					mu.Lock()
					lines = append(lines, sc.Text())
					mu.Unlock()
				}
			}(conn)
		}
	}()

	cfg := e2eBaseConfig(t, []OutputConfig{
		{
			Name:     "syslog-out",
			Type:     "syslog",
			Endpoint: ln.Addr().String(),
			OCSF:     true,
			Extra:    map[string]interface{}{"transport": "tcp"},
		},
	})

	a, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = a.Stop() }()

	a.ingestCh <- e2eSampleSignals()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(lines)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	joined := strings.Join(lines, "\n")
	mu.Unlock()

	if !strings.Contains(joined, "dhost=api.anthropic.com") || !strings.Contains(joined, "sproc=claude.exe") {
		t.Fatalf("expected CEF dhost and sproc in syslog output, got: %s", joined)
	}
}

func TestAgentE2E_SIEMOutageWALDrain(t *testing.T) {
	var failRequests atomic.Bool
	failRequests.Store(true)

	var mu sync.Mutex
	var delivered int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services/collector/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/services/collector/event" {
			if failRequests.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"text":"internal error","code":5}`))
				return
			}
			mu.Lock()
			delivered++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := e2eBaseConfig(t, []OutputConfig{
		{
			Name:     "splunk-out",
			Type:     "splunk_hec",
			Endpoint: srv.URL,
			OCSF:     true,
			Auth:     map[string]string{"token": "splunk-test-token"},
		},
	})

	a, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = a.Stop() }()

	a.ingestCh <- e2eSampleSignals()

	// Wait for initial failed delivery to land in WAL.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a.buffer.Stats()["buffered_batches"] > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if a.buffer.Stats()["buffered_batches"] == 0 {
		t.Fatal("expected failed batch to be written to WAL buffer")
	}

	// Recover SIEM and verify WAL drains.
	failRequests.Store(false)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := delivered
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	n := delivered
	mu.Unlock()
	if n == 0 {
		t.Fatal("expected WAL to drain signal batch after SIEM recovered")
	}
}
