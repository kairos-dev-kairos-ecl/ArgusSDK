package otlp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kairos-dev-kairos-ecl/ArgusSDK/pkg/signal"
)

func startTestCollector(t *testing.T, cfg Config) (*Collector, chan signal.Batch, string) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}

	c := New(cfg)
	out := make(chan signal.Batch, 16)
	ctx, cancel := context.WithCancel(context.Background())

	if err := c.startOnListener(ctx, lis, out); err != nil {
		cancel()
		_ = lis.Close()
		t.Fatalf("startOnListener: %v", err)
	}

	t.Cleanup(func() {
		cancel()
		_ = c.Close()
	})

	return c, out, "http://" + c.Addr()
}

func postTraces(t *testing.T, baseURL, payload string) *http.Response {
	t.Helper()
	resp, err := http.Post(baseURL+"/v1/traces", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("http.Post: %v", err)
	}
	return resp
}

func TestOTLP_MCPToolsCall(t *testing.T) {
	_, out, baseURL := startTestCollector(t, Config{
		AppID: "fallback-app",
		Env:   "dev",
	})

	payload := `{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "service.name", "value": {"stringValue": "mcp-client"}},
					{"key": "deployment.environment.name", "value": {"stringValue": "prod"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "0102030405060708090a0b0c0d0e0f10",
					"spanId": "1112131415161718",
					"parentSpanId": "0000000000000001",
					"name": "tools/call",
					"startTimeUnixNano": "1700000000000000000",
					"endTimeUnixNano": "1700000000050000000",
					"status": {"code": 1},
					"attributes": [
						{"key": "mcp.method.name", "value": {"stringValue": "tools/call"}},
						{"key": "mcp.session.id", "value": {"stringValue": "sess-123"}},
						{"key": "mcp.protocol.version", "value": {"stringValue": "2025-03-26"}},
						{"key": "gen_ai.tool.name", "value": {"stringValue": "weather_lookup"}},
						{"key": "server.address", "value": {"stringValue": "mcp.internal:8443"}}
					]
				}]
			}]
		}]
	}`

	resp := postTraces(t, baseURL, payload)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q; want application/json", ct)
	}

	select {
	case batch := <-out:
		if batch.AppID != "mcp-client" {
			t.Errorf("batch.AppID = %q; want mcp-client", batch.AppID)
		}
		if batch.Env != "prod" {
			t.Errorf("batch.Env = %q; want prod", batch.Env)
		}
		if len(batch.Signals) != 1 {
			t.Fatalf("len(Signals) = %d; want 1", len(batch.Signals))
		}
		sig := batch.Signals[0]
		if sig.SignalID == "" {
			t.Error("SignalID is empty")
		}
		if sig.Layer != signal.L8Agents {
			t.Errorf("Layer = %v; want L8Agents", sig.Layer)
		}
		if sig.Category != "mcp.tools/call" {
			t.Errorf("Category = %q; want mcp.tools/call", sig.Category)
		}
		if sig.Severity != signal.SeverityInfo {
			t.Errorf("Severity = %v; want SeverityInfo", sig.Severity)
		}
		if sig.DurationMS != 50 {
			t.Errorf("DurationMS = %v; want 50", sig.DurationMS)
		}
		if sig.Timestamp.UnixNano() != 1700000000000000000 {
			t.Errorf("Timestamp = %d; want 1700000000000000000", sig.Timestamp.UnixNano())
		}

		var ctxMap map[string]any
		if err := json.Unmarshal(sig.ContextJSON, &ctxMap); err != nil {
			t.Fatalf("unmarshal ContextJSON: %v", err)
		}
		if ctxMap["mcp.method.name"] != "tools/call" {
			t.Errorf("ctx mcp.method.name = %v", ctxMap["mcp.method.name"])
		}
		if ctxMap["mcp.session.id"] != "sess-123" {
			t.Errorf("ctx mcp.session.id = %v", ctxMap["mcp.session.id"])
		}
		if ctxMap["mcp.protocol.version"] != "2025-03-26" {
			t.Errorf("ctx mcp.protocol.version = %v", ctxMap["mcp.protocol.version"])
		}
		if ctxMap["url"] != "mcp.internal:8443" {
			t.Errorf("ctx url = %v; want mcp.internal:8443", ctxMap["url"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for batch")
	}
}

func TestOTLP_GenAIExecuteTool(t *testing.T) {
	_, out, baseURL := startTestCollector(t, Config{
		AppID: "agent-app",
		Env:   "staging",
	})

	payload := `{
		"resourceSpans": [{
			"resource": {"attributes": []},
			"scopeSpans": [{
				"spans": [{
					"traceId": "aaaa",
					"spanId": "bbbb",
					"name": "execute_tool search_docs",
					"startTimeUnixNano": 1700000001000000000,
					"endTimeUnixNano": 1700000001125000000,
					"status": {"code": 2},
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "execute_tool"}},
						{"key": "gen_ai.tool.name", "value": {"stringValue": "search_docs"}},
						{"key": "gen_ai.agent.name", "value": {"stringValue": "researcher"}},
						{"key": "error.type", "value": {"stringValue": "TimeoutError"}}
					]
				}]
			}]
		}]
	}`

	resp := postTraces(t, baseURL, payload)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}

	select {
	case batch := <-out:
		if batch.AppID != "agent-app" || batch.Env != "staging" {
			t.Errorf("fallback AppID/Env = %q/%q; want agent-app/staging", batch.AppID, batch.Env)
		}
		if len(batch.Signals) != 1 {
			t.Fatalf("len(Signals) = %d; want 1", len(batch.Signals))
		}
		sig := batch.Signals[0]
		if sig.Layer != signal.L8Agents {
			t.Errorf("Layer = %v; want L8Agents", sig.Layer)
		}
		if sig.Category != "agent.tool_call" {
			t.Errorf("Category = %q; want agent.tool_call", sig.Category)
		}
		if sig.Severity != signal.SeverityMedium {
			t.Errorf("Severity = %v; want SeverityMedium", sig.Severity)
		}
		if sig.DurationMS != 125 {
			t.Errorf("DurationMS = %v; want 125", sig.DurationMS)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for batch")
	}
}

func TestOTLP_LLMChat(t *testing.T) {
	_, out, baseURL := startTestCollector(t, Config{
		AppID: "chat-svc",
		Env:   "prod",
	})

	payload := `{
		"resourceSpans": [{
			"resource": {
				"attributes": [
					{"key": "service.name", "value": {"stringValue": "chat-api"}},
					{"key": "deployment.environment", "value": {"stringValue": "production"}}
				]
			},
			"scopeSpans": [{
				"spans": [{
					"traceId": "t1",
					"spanId": "s1",
					"name": "chat gpt-4o",
					"startTimeUnixNano": "1700000002000000000",
					"endTimeUnixNano": "1700000002500000000",
					"attributes": [
						{"key": "gen_ai.operation.name", "value": {"stringValue": "chat"}},
						{"key": "gen_ai.system", "value": {"stringValue": "openai"}},
						{"key": "gen_ai.request.model", "value": {"stringValue": "gpt-4o"}},
						{"key": "gen_ai.response.model", "value": {"stringValue": "gpt-4o-2024-08-06"}},
						{"key": "gen_ai.usage.input_tokens", "value": {"intValue": "150"}},
						{"key": "gen_ai.usage.output_tokens", "value": {"intValue": 42}},
						{"key": "gen_ai.prompt", "value": {"stringValue": "secret user prompt"}},
						{"key": "url.full", "value": {"stringValue": "https://api.openai.com/v1/chat/completions"}}
					]
				}]
			}]
		}]
	}`

	resp := postTraces(t, baseURL, payload)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}

	select {
	case batch := <-out:
		if batch.AppID != "chat-api" || batch.Env != "production" {
			t.Errorf("AppID/Env = %q/%q; want chat-api/production", batch.AppID, batch.Env)
		}
		if len(batch.Signals) != 1 {
			t.Fatalf("len(Signals) = %d; want 1", len(batch.Signals))
		}
		sig := batch.Signals[0]
		if sig.Layer != signal.L9APIGateway {
			t.Errorf("Layer = %v; want L9APIGateway", sig.Layer)
		}
		if sig.Category != "llm.chat" {
			t.Errorf("Category = %q; want llm.chat", sig.Category)
		}
		if sig.Severity != signal.SeverityInfo {
			t.Errorf("Severity = %v; want SeverityInfo", sig.Severity)
		}

		var ctxMap map[string]any
		if err := json.Unmarshal(sig.ContextJSON, &ctxMap); err != nil {
			t.Fatalf("unmarshal ContextJSON: %v", err)
		}
		if _, leaked := ctxMap["gen_ai.prompt"]; leaked {
			t.Error("ContextJSON must not include raw prompt")
		}
		if ctxMap["gen_ai.provider.name"] != "openai" {
			t.Errorf("gen_ai.provider.name = %v; want openai", ctxMap["gen_ai.provider.name"])
		}
		if ctxMap["gen_ai.usage.input_tokens"] != float64(150) {
			t.Errorf("input_tokens = %v; want 150", ctxMap["gen_ai.usage.input_tokens"])
		}
		if ctxMap["gen_ai.usage.output_tokens"] != float64(42) {
			t.Errorf("output_tokens = %v; want 42", ctxMap["gen_ai.usage.output_tokens"])
		}
		if ctxMap["url"] != "https://api.openai.com/v1/chat/completions" {
			t.Errorf("url = %v", ctxMap["url"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for batch")
	}
}

func TestOTLP_IgnoresNonAISpans(t *testing.T) {
	_, out, baseURL := startTestCollector(t, Config{
		AppID: "web-svc",
		Env:   "prod",
	})

	payload := `{
		"resourceSpans": [{
			"resource": {"attributes": [{"key": "service.name", "value": {"stringValue": "web-api"}}]},
			"scopeSpans": [{
				"spans": [{
					"traceId": "t1",
					"spanId": "s1",
					"name": "GET /healthz",
					"startTimeUnixNano": "1700000000000000000",
					"endTimeUnixNano": "1700000000001000000",
					"attributes": [
						{"key": "http.request.method", "value": {"stringValue": "GET"}},
						{"key": "http.response.status_code", "value": {"intValue": 200}}
					]
				}]
			}]
		}]
	}`

	resp := postTraces(t, baseURL, payload)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", resp.StatusCode)
	}

	select {
	case batch := <-out:
		t.Fatalf("expected no batch for non-AI spans, got %+v", batch)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestOTLP_ErrorHandling(t *testing.T) {
	_, _, baseURL := startTestCollector(t, Config{
		MaxBodyBytes: 64,
	})

	// 405 wrong method
	getResp, err := http.Get(baseURL + "/v1/traces")
	if err != nil {
		t.Fatalf("http.Get: %v", err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d; want 405", getResp.StatusCode)
	}

	// 400 malformed JSON
	badResp := postTraces(t, baseURL, `{not valid json`)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed JSON status = %d; want 400", badResp.StatusCode)
	}

	// 413 oversized body (> 64 bytes)
	oversized := bytes.Repeat([]byte("a"), 128)
	bigResp, err := http.Post(baseURL+"/v1/traces", "application/json", bytes.NewReader(oversized))
	if err != nil {
		t.Fatalf("http.Post oversized: %v", err)
	}
	bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized status = %d; want 413", bigResp.StatusCode)
	}
}

func TestOTLP_HealthAndClose(t *testing.T) {
	c := New(Config{})
	if c.Name() != "otlp_http" {
		t.Errorf("Name() = %q; want otlp_http", c.Name())
	}
	if err := c.Health(context.Background()); err == nil {
		t.Error("expected Health error before Start")
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	out := make(chan signal.Batch, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := c.startOnListener(ctx, lis, out); err != nil {
		t.Fatalf("startOnListener: %v", err)
	}
	if err := c.Health(context.Background()); err != nil {
		t.Errorf("Health after Start = %v; want nil", err)
	}

	if err := c.Close(); err != nil {
		t.Errorf("Close = %v; want nil", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close = %v; want nil", err)
	}
	if err := c.Health(context.Background()); err == nil {
		t.Error("expected Health error after Close")
	}
}
