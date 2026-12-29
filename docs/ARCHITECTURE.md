# ArgusSDK Architecture & Data Workflows

This document describes the internal architecture, platform collectors, OTLP GenAI/MCP ingestion, OCSF v1.3.0 mapping, and resilient delivery pipeline of `argus-agent`.

See the [README](../README.md#architecture) for the overview diagram.

---

## Repository Structure

```text
ArgusSDK/
├── cmd/argus-agent/           # CLI entry point, Viper/env config, Windows SCM service
├── config/                    # Default (local-mode) and annotated example agent.yaml
├── deploy/kubernetes/         # Kubernetes ConfigMap + non-root Deployment manifest
├── docs/                      # Architecture, configuration, releasing guides & visual assets
├── gen/go/sdk/v1/             # Generated gRPC/Protobuf stubs (from proto/sdk/v1/)
├── internal/
│   ├── agent/                 # Lifecycle wiring, ingest loop, SIGHUP reload, /healthz /readyz /metrics
│   ├── auth/                  # Local deterministic registrar & XDR remote registration/refresh
│   ├── buffer/                # Segmented disk WAL (wal-*.seg) with size-budget eviction & backoff drain
│   ├── collector/
│   │   ├── euc/               # Cross-platform Shadow-AI collector (Windows ETW, Linux eBPF/DNS, macOS)
│   │   ├── llm/               # Local gRPC/Unix-socket SDK ingest listener (:5002)
│   │   └── otlp/              # OTLP/HTTP JSON receiver (:4318) for OpenTelemetry GenAI & MCP spans
│   ├── connector/             # Dispatcher (worker pool + OnFailure), TLS 1.3 builder, and adapters:
│   │   ├── argusxdr/          # Mode 1: native ArgusSignal protobuf over gRPC/TLS
│   │   ├── elastic/           # Mode 2: Elasticsearch/OpenSearch /_bulk (ECS + embedded OCSF)
│   │   ├── factory/           # Config-driven connector builder (name-keyed routing)
│   │   ├── kafka/             # Mode 2: Apache Kafka producer (franz-go, SASL, compression)
│   │   ├── splunk/            # Mode 2: Splunk HEC NDJSON (/services/collector/event)
│   │   └── syslog/            # Mode 2: CEF / RFC 5424 over UDP, TCP, or TLS 1.3
│   ├── dryrun/                # Offline signal validation & OCSF schema dry-run harness
│   ├── ocsf/                  # OCSF v1.3.0 mapper (4003, 4001, 6003, 4002, 2004, 1004, 1005, 6005, 6001)
│   └── secrets/               # AES-256-GCM encrypted state store (agent-state.json)
├── packaging/
│   ├── linux/{nfpm,systemd}/  # .deb / .rpm maintainer scripts & hardened systemd unit
│   ├── macos/                 # launchd plist, install.sh, uninstall.sh
│   └── windows/               # WiX v4/v5 MSI definition (ACLs + Windows service)
├── pkg/signal/                # Public Go signal types & proto conversion helpers
├── proto/sdk/v1/              # buf-managed SDKIngestService protobuf schema
├── test/llmsignal/            # Local Ollama / vLLM end-to-end test suite
└── testdata/dryrun/           # Sample signal fixtures
```

---

## 1. Endpoint Collectors (`internal/collector/euc/`)

Each platform implements `euc.OSCollector` behind OS build tags, sharing a unified built-in AI service catalog (`catalog.go`), label-boundary suffix matcher (`netcommon.go`), and live hot-reloadable `watchList`:

| Platform | Cloud-AI Detection | Local-Inference Detection | Process Attribution | Privilege / Degradation |
|---|---|---|---|---|
| **Windows** (`windows.go`) | Real-time ETW `Microsoft-Windows-DNS-Client` (Event ID `3006`) + `Kernel-Network` | `gopsutil` TCP table poll (5s) with 30s cross-poll dedup | `OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)` + `QueryFullProcessImageNameW` | `Performance Log Users` for ETW; degrades to `gopsutil` local-port polling if denied |
| **Linux** (`linux.go`, `linux_dns.go`) | `dnsCache` IP→host map + `gopsutil` `ESTABLISHED` TCP table poll (2s) + optional `AF_PACKET` DNS query sniffer | `gopsutil` TCP table poll (2s) | `gopsutil/v4/process` PID lookup; usually blank for other users' processes | None required; `CAP_NET_RAW` enables the DNS sniffer |
| **macOS** (`darwin.go`) | `dnsCache` IP→host map + `gopsutil` `ESTABLISHED` TCP table poll (2s) | `gopsutil` `LISTEN` / loopback `ESTABLISHED` poll (2s) | `gopsutil/v4/process` PID lookup | Root: without it, `lsof` shows only the agent's own connections. Installed in `/Library/ArgusSDK`, which only root can change |

**Linux eBPF is not active yet.** The code to load `tcp_v4_connect`/`tcp_v6_connect`
kprobes exists, but the committed object files (`tcpconnect_bpfel.o`,
`tcpconnect_bpfeb.o`) are placeholders with no program in them. Loading fails, the
agent logs a warning and sets `argus_euc_degraded` to 1, and the polling path above does
the work. Enabling it means compiling `bpf/tcpconnect.c` with `bpf2go`.

---

## 2. AI Agent & MCP Telemetry (`internal/collector/otlp/`)

The OTLP/HTTP JSON receiver (`POST /v1/traces` on `127.0.0.1:4318` by default) ingests OpenTelemetry GenAI and Model Context Protocol (MCP) spans from instrumented agents and gateways. Non-AI spans are ignored.

| Span Attributes | Signal Layer | Category | Key Extracted Metadata (`ContextJSON`) |
|---|---|---|---|
| `mcp.method.name` (e.g. `tools/call`) | `L8Agents` | `mcp.<method>` | `mcp.method.name`, `mcp.session.id`, `mcp.protocol.version`, `gen_ai.tool.name` |
| `gen_ai.operation.name == "execute_tool"` | `L8Agents` | `agent.tool_call` | `gen_ai.tool.name`, `gen_ai.agent.name`, `error.type` |
| `gen_ai.operation.name` in `invoke_agent`, `create_agent` | `L8Agents` | `agent.<operation>` | `gen_ai.agent.name`, `gen_ai.provider.name`, `gen_ai.request.model` |
| Other `gen_ai.*` (`chat`, `embeddings`, etc.) | `L9APIGateway` | `llm.<operation>` | `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.usage.*_tokens`, `url` |

Raw prompts and completions are deliberately excluded from extracted `ContextJSON` metadata.

---

## 3. OCSF v1.3.0 Normalization (`internal/ocsf/`)

| Signal Source / Layer | OCSF Class UID & Name | Key Mapped Fields |
|---|---|---|
| `euc.ai_access` | `4003` **DNS Activity** (`Query`) | `query.hostname`, `dst_endpoint.hostname`, `actor.process.name`, `actor.user.name` |
| `euc.local_inference` | `4001` **Network Activity** (`Open`) | `dst_endpoint.ip`, `dst_endpoint.port`, `actor.process.name`, `actor.user.name` |
| `L8Agents` (`mcp.*`, `agent.*`), `L3`, `L5` | `6003` **API Activity** | `api.operation`, `api.service.name`, `api.request.uid`, `actor.*`, `src_endpoint` |
| `L9APIGateway` (OTLP `llm.*` / SDK HTTP) | `4002` **HTTP Activity** | `http_request.http_method`, `http_request.url` (`url_string`, `hostname`, `scheme`, `path`), `http_response.code` |
| `L6Safety`, `LDecision` | `2004` **Detection Finding** | `finding_info.uid`, `finding_info.title`, `finding_info.analytic`, `action_id`, `metadata.profiles` |
| `L7RAGRetrieval` | `6005` **Datastore Activity** | `databucket.name`, `actor.*`, `src_endpoint` |
| `L10Application` | `6001` **Web Resources Activity** | `web_resources[].url_string`, `actor.*` |
| `L1Hardware`, `L4Transformer` | `1004` **Memory Activity** | `device.hostname`, `process.name`, `action_id`, `metadata.profiles` |
| `L2ModelWeights` | `1005` **Module Activity** | `device.hostname`, `module.name`, `process.name`, `action_id`, `metadata.profiles` |

- **Elasticsearch / OpenSearch (`internal/connector/elastic/`):** Projects key ECS fields (`@timestamp`, `event.*`, `dns.question.name`, `destination.*`, `process.name`, `user.name`, `trace.id`) alongside the full `ocsf` object.
- **Syslog (`internal/connector/syslog/`):** Emits sanitized `CEF:0|Argus|SDK|1.0|...` lines with `dhost=`, `dpt=`, `sproc=`, `suser=` extensions and optional RFC 5424 header framing (`rfc5424: true`).

---

## 4. Resilient Delivery & Outage Recovery

```mermaid
sequenceDiagram
    participant C as Collectors (EUC / OTLP / gRPC)
    participant A as Agent ingestLoop
    participant D as Dispatcher (4 workers)
    participant S as SIEM Output
    participant W as Disk WAL (wal-*.seg)

    C->>A: signal.Batch
    A->>D: Enqueue(DispatchJob)
    alt Dispatcher queue full
        A->>W: buffer.Write(batch)
    else Queued
        D->>S: c.Send(ctx, batch)
        alt SIEM reachable
            S-->>D: DeliveryAck (delivered)
        else SIEM unreachable / HTTP 5xx
            S-->>D: error
            D->>W: OnFailure -> buffer.Write(batch)
        end
    end
    loop Every flush_interval (5s) + backoff
        W->>A: drainOnce -> deliver(batch)
        A->>D: Enqueue(DispatchJob)
        D->>S: c.Send(ctx, batch)
    end
```

- **Startup resilience:** If a configured SIEM is temporarily unreachable at startup (transient dial/HTTP error), the agent still starts, keeps the connector registered, buffers signals to the disk WAL, and retries `Connect` in the background every 10s. Static configuration errors (missing endpoint/token/topic) fail fast.
- **Buffer limit:** the WAL holds up to `buffer.max_size_mb` (256 by default). Past that the oldest segment is dropped and counted in `argus_buffer_dropped_batches`.
- **Config errors:** a config file that is unreadable or not valid YAML stops the agent with an error. On Windows it is also written to the Application event log.

---

## 5. Security Model & Observability

- **Transport:** `connector.NewTLSConfig` enforces `TLS 1.3` minimum and never sets `InsecureSkipVerify`.
- **Secrets:** Output credentials support `${ENV_VAR}` expansion at runtime; remote-mode XDR identity/credentials are stored AES-256-GCM encrypted in `agent-state.json` (`ARGUS_MASTER_KEY`).
- **Least privilege:** Linux `systemd` runs as `argus-agent` with `NoNewPrivileges=true` and `ProtectSystem=strict`; macOS `launchd` runs as root, because macOS hides other users' connections from restricted accounts; Kubernetes runs as non-root UID `65532`; Windows MSI locks `C:\ProgramData\argus-agent` ACLs to `Administrators`/`SYSTEM` write and `Users` read/execute.
- **Bounded SIGHUP reload:** Only `ingest.euc` watch lists and `logging.level` reload on `SIGHUP`; outputs, TLS, and auth topology require a service restart.
- **Observability (`127.0.0.1:9090`):**
  - `GET /healthz`: process liveness (`200 ok`)
  - `GET /readyz`: readiness (`200` when started and registered connectors pass health checks; `503` otherwise)
  - `GET /metrics`: Prometheus counters/gauges for `argus_dispatch_{accepted,delivered,failed,dropped}_total`, `argus_buffer_{buffered_batches,buffered_bytes,dropped_batches}`, and `argus_euc_degraded`.
