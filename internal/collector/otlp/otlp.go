// Package otlp implements an OTLP/HTTP JSON collector for GenAI and MCP
// OpenTelemetry spans. It listens for POST /v1/traces requests, filters for
// spans carrying gen_ai.* or mcp.* attributes, classifies them into ArgusSDK
// layers (L8Agents / L9APIGateway), and emits normalized signal.Batch values.
package otlp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kairos-dev-kairos-ecl/ArgusSDK/internal/collector"
	"github.com/kairos-dev-kairos-ecl/ArgusSDK/pkg/signal"
)

const (
	defaultHTTPAddr     = "127.0.0.1:4318"
	defaultMaxBodyBytes = 4 << 20 // 4 MB
)

// Config holds listener and default metadata configuration for the OTLP collector.
type Config struct {
	// HTTPAddr is the TCP address the OTLP/HTTP server listens on.
	// Default: "127.0.0.1:4318".
	HTTPAddr string

	// AppID is the fallback application identifier when resource attribute
	// service.name is absent.
	AppID string

	// Env is the fallback environment name when resource attributes
	// deployment.environment.name and deployment.environment are absent.
	Env string

	// MaxBodyBytes caps the maximum inbound HTTP request body size in bytes.
	// Default: 4 MB (4 << 20).
	MaxBodyBytes int64
}

// Collector receives OTLP/HTTP JSON trace payloads on POST /v1/traces and emits
// classified GenAI and MCP signal batches onto the shared ingest channel.
type Collector struct {
	cfg    Config
	mu     sync.RWMutex
	server *http.Server
	lis    net.Listener
	closed bool
	done   chan struct{}
	once   sync.Once
}

// New creates an OTLP/HTTP collector. Call Start to begin accepting traces.
func New(cfg Config) *Collector {
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = defaultHTTPAddr
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMaxBodyBytes
	}
	return &Collector{
		cfg:  cfg,
		done: make(chan struct{}),
	}
}

// Name implements collector.Collector.
func (c *Collector) Name() string { return "otlp_http" }

// Addr returns the bound listener address, or empty string if not started.
func (c *Collector) Addr() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.lis == nil {
		return ""
	}
	return c.lis.Addr().String()
}

// Start binds the configured HTTPAddr and begins serving POST /v1/traces.
func (c *Collector) Start(ctx context.Context, out chan<- signal.Batch) error {
	lis, err := net.Listen("tcp", c.cfg.HTTPAddr)
	if err != nil {
		return err
	}
	return c.startOnListener(ctx, lis, out)
}

// startOnListener attaches the HTTP server to lis and starts serving.
// It is used by Start and by tests binding "127.0.0.1:0".
func (c *Collector) startOnListener(ctx context.Context, lis net.Listener, out chan<- signal.Batch) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/traces", c.handleTraces(out))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	c.mu.Lock()
	c.server = srv
	c.lis = lis
	c.mu.Unlock()

	go func() {
		_ = srv.Serve(lis)
	}()

	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-c.done:
		}
	}()

	return nil
}

// Health returns nil if the HTTP server has been started and is not closed.
func (c *Collector) Health(_ context.Context) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.server == nil {
		return fmt.Errorf("otlp_http: server not started")
	}
	if c.closed {
		return fmt.Errorf("otlp_http: server closed")
	}
	return nil
}

// Close gracefully shuts down the HTTP server with a 5-second timeout.
// It is safe to call Close multiple times.
func (c *Collector) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.mu.Lock()
		srv := c.server
		c.closed = true
		c.mu.Unlock()

		if srv != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		}
	})
	return nil
}

// ensure Collector satisfies collector.Collector at compile time.
var _ collector.Collector = (*Collector)(nil)

func (c *Collector) handleTraces(out chan<- signal.Batch) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		limitedBody := http.MaxBytesReader(w, r.Body, c.cfg.MaxBodyBytes)
		body, err := io.ReadAll(limitedBody)
		if err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}

		var req otlpExportTraceRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "malformed OTLP JSON", http.StatusBadRequest)
			return
		}

		for _, rs := range req.ResourceSpans {
			batch, ok := c.buildBatch(rs)
			if !ok {
				continue
			}
			select {
			case out <- batch:
			case <-r.Context().Done():
				http.Error(w, "request cancelled", http.StatusServiceUnavailable)
				return
			case <-c.done:
				http.Error(w, "collector shutting down", http.StatusServiceUnavailable)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}
}

func (c *Collector) buildBatch(rs otlpResourceSpans) (signal.Batch, bool) {
	resAttrs := attrsToMap(rs.Resource.Attributes)

	appID := c.cfg.AppID
	if v, ok := strAttr(resAttrs, "service.name"); ok && v != "" {
		appID = v
	}

	env := c.cfg.Env
	if v, ok := strAttr(resAttrs, "deployment.environment.name"); ok && v != "" {
		env = v
	} else if v, ok := strAttr(resAttrs, "deployment.environment"); ok && v != "" {
		env = v
	}

	var signals []signal.Signal
	for _, ss := range rs.ScopeSpans {
		for _, sp := range ss.Spans {
			sig, ok := convertSpan(sp, appID, env)
			if !ok {
				continue
			}
			signals = append(signals, sig)
		}
	}

	if len(signals) == 0 {
		return signal.Batch{}, false
	}

	return signal.Batch{
		AppID:   appID,
		Env:     env,
		Signals: signals,
	}, true
}

func convertSpan(sp otlpSpan, appID, env string) (signal.Signal, bool) {
	attrs := attrsToMap(sp.Attributes)

	var hasGenAI, hasMCP bool
	for k := range attrs {
		if strings.HasPrefix(k, "gen_ai.") {
			hasGenAI = true
		} else if strings.HasPrefix(k, "mcp.") {
			hasMCP = true
		}
	}
	if !hasGenAI && !hasMCP {
		return signal.Signal{}, false
	}

	mcpMethod, _ := strAttr(attrs, "mcp.method.name")
	genAIOp, _ := strAttr(attrs, "gen_ai.operation.name")

	var layer signal.Layer
	var category string
	switch {
	case mcpMethod != "":
		layer = signal.L8Agents
		category = "mcp." + mcpMethod
	case genAIOp == "execute_tool":
		layer = signal.L8Agents
		category = "agent.tool_call"
	case genAIOp == "invoke_agent" || genAIOp == "create_agent":
		layer = signal.L8Agents
		category = "agent." + genAIOp
	case hasGenAI:
		layer = signal.L9APIGateway
		if genAIOp != "" {
			category = "llm." + genAIOp
		} else {
			category = "llm.inference"
		}
	default:
		layer = signal.L8Agents
		category = "mcp.event"
	}

	errorType, _ := strAttr(attrs, "error.type")
	severity := signal.SeverityInfo
	if sp.Status.Code == 2 || errorType != "" {
		severity = signal.SeverityMedium
	}

	ts := time.Now().UTC()
	if sp.StartTimeUnixNano > 0 {
		ts = time.Unix(0, int64(sp.StartTimeUnixNano)).UTC()
	}

	var durMS float32
	if sp.EndTimeUnixNano > sp.StartTimeUnixNano && sp.StartTimeUnixNano > 0 {
		durMS = float32(sp.EndTimeUnixNano-sp.StartTimeUnixNano) / 1e6
	}

	ctxMap := buildContextMap(sp.Name, attrs)
	ctxJSON, err := json.Marshal(ctxMap)
	if err != nil {
		ctxJSON = []byte("{}")
	}

	sessionID, _ := strAttr(attrs, "mcp.session.id")

	return signal.Signal{
		SignalID:     newSignalID(),
		TraceID:      sp.TraceID,
		SpanID:       sp.SpanID,
		ParentSpanID: sp.ParentSpanID,
		Layer:        layer,
		Category:     category,
		Severity:     severity,
		AppID:        appID,
		Env:          env,
		Timestamp:    ts,
		DurationMS:   durMS,
		ContextJSON:  ctxJSON,
		SessionID:    sessionID,
	}, true
}

func buildContextMap(spanName string, attrs map[string]otlpAnyValue) map[string]any {
	ctxMap := make(map[string]any)
	if spanName != "" {
		ctxMap["span_name"] = spanName
	}

	stringKeys := []string{
		"gen_ai.operation.name",
		"gen_ai.request.model",
		"gen_ai.response.model",
		"gen_ai.tool.name",
		"gen_ai.agent.name",
		"mcp.method.name",
		"mcp.session.id",
		"mcp.protocol.version",
		"error.type",
	}
	for _, k := range stringKeys {
		if v, ok := strAttr(attrs, k); ok && v != "" {
			ctxMap[k] = v
		}
	}

	if v, ok := strAttr(attrs, "gen_ai.provider.name"); ok && v != "" {
		ctxMap["gen_ai.provider.name"] = v
	} else if v, ok := strAttr(attrs, "gen_ai.system"); ok && v != "" {
		ctxMap["gen_ai.provider.name"] = v
	}

	if v, ok := intAttr(attrs, "gen_ai.usage.input_tokens"); ok {
		ctxMap["gen_ai.usage.input_tokens"] = v
	}
	if v, ok := intAttr(attrs, "gen_ai.usage.output_tokens"); ok {
		ctxMap["gen_ai.usage.output_tokens"] = v
	}

	if v, ok := strAttr(attrs, "url.full"); ok && v != "" {
		ctxMap["url"] = v
	} else if v, ok := strAttr(attrs, "server.address"); ok && v != "" {
		ctxMap["url"] = v
	}

	return ctxMap
}

func newSignalID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// --- OTLP/HTTP JSON wire types ---

type otlpExportTraceRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpScopeSpans struct {
	Spans []otlpSpan `json:"spans"`
}

type otlpSpan struct {
	TraceID           string         `json:"traceId"`
	SpanID            string         `json:"spanId"`
	ParentSpanID      string         `json:"parentSpanId"`
	Name              string         `json:"name"`
	StartTimeUnixNano flexInt64      `json:"startTimeUnixNano"`
	EndTimeUnixNano   flexInt64      `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue `json:"attributes"`
	Status            otlpStatus     `json:"status"`
}

type otlpStatus struct {
	Code    flexStatusCode `json:"code"`
	Message string         `json:"message"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string    `json:"stringValue"`
	IntValue    *flexInt64 `json:"intValue"`
	DoubleValue *float64   `json:"doubleValue"`
	BoolValue   *bool      `json:"boolValue"`
}

type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		if unquoted == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(unquoted, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

type flexStatusCode int32

func (f *flexStatusCode) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		switch unquoted {
		case "", "STATUS_CODE_UNSET":
			*f = 0
		case "STATUS_CODE_OK":
			*f = 1
		case "STATUS_CODE_ERROR":
			*f = 2
		default:
			v, err := strconv.ParseInt(unquoted, 10, 32)
			if err != nil {
				return err
			}
			*f = flexStatusCode(v)
		}
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return err
	}
	*f = flexStatusCode(v)
	return nil
}

func attrsToMap(kvs []otlpKeyValue) map[string]otlpAnyValue {
	m := make(map[string]otlpAnyValue, len(kvs))
	for _, kv := range kvs {
		m[kv.Key] = kv.Value
	}
	return m
}

func strAttr(attrs map[string]otlpAnyValue, key string) (string, bool) {
	v, ok := attrs[key]
	if !ok || v.StringValue == nil {
		return "", false
	}
	return *v.StringValue, true
}

func intAttr(attrs map[string]otlpAnyValue, key string) (int64, bool) {
	v, ok := attrs[key]
	if !ok || v.IntValue == nil {
		return 0, false
	}
	return int64(*v.IntValue), true
}
