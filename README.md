<p align="center">
  <img src="docs/assets/argus-logo.png" alt="Argus" width="200"/>
</p>

# ArgusSDK — Shadow-AI & GenAI Visibility Agent

**ArgusSDK (`argus-agent`)** is a lightweight, open-source endpoint and telemetry collection agent that gives security teams visibility into Shadow-AI and AI-agent activity on **Windows and Linux**, with macOS support still limited — normalizing detections to **OCSF v1.3.0** and delivering them reliably to **Kafka, Splunk HEC, Elasticsearch, Syslog, or ArgusXDR**.

---

## Why ArgusSDK?

Engineering, support, and analyst teams adopt AI tools faster than security teams can inventory them — Copilot, Cursor, Windsurf, Claude, ChatGPT, Gemini, local Ollama/LM Studio/vLLM runtimes, and autonomous MCP-enabled agents. Existing EDR/DLP often misses these signals or lacks AI-specific normalization.

**ArgusSDK** bridges both worlds in one low-privilege, observe-only agent:
1. **Endpoint Shadow-AI Discovery (EUC):** Detects cloud AI services (by DNS/IP) and local inference ports (`11434`, `1234`, `8000`) with process attribution.
2. **AI Agent & MCP Telemetry (OTLP):** Accepts OpenTelemetry GenAI and Model Context Protocol (`mcp.*`, `execute_tool`, `chat`) spans over `POST /v1/traces`.
3. **Resilient SIEM Delivery:** Normalizes to OCSF v1.3.0 and delivers through a 4-worker dispatcher backed by a disk Write-Ahead Log (`wal-*.seg`) so events survive a SIEM outage. The log is capped (256 MB by default); past that, the oldest events are dropped and counted.

> **Scope (by design):** ArgusSDK is **observe-only**. Enforcement (allow, alert, or block) belongs in your firewall, proxy/CASB, EDR, or MDM consuming ArgusSDK's OCSF output.

---

## Architecture

```mermaid
flowchart LR
    subgraph Sources["Signal Sources"]
        W["Windows\nETW DNS-Client + gopsutil"]
        L["Linux\nDNS IP-Cache + gopsutil\n(optional DNS sniffer)"]
        M["macOS\nDNS IP-Cache + gopsutil"]
        O["AI Agents & MCP\nOTLP/HTTP :4318 + gRPC :5002"]
    end

    subgraph Agent["ArgusSDK Agent"]
        I["Ingest Loop"] --> OCSF["OCSF v1.3.0 Mapper"] --> D["Dispatcher (4 workers)"]
        D <-->|OnFailure / Drain| WAL["Disk WAL Buffer\n+ Auto-Reconnect"]
        OBS["/healthz  /readyz  /metrics"]
    end

    subgraph Outputs["SIEM & XDR Destinations"]
        K["Apache Kafka\n(OCSF JSON)"]
        SP["Splunk HEC\n(OCSF NDJSON)"]
        ES["Elasticsearch\n(ECS + OCSF)"]
        SY["Syslog\n(CEF / RFC 5424)"]
        XDR["ArgusXDR\n(Native Proto gRPC)"]
    end

    W & L & M & O --> I
    D --> K & SP & ES & SY & XDR
```

---

## Data Workflow & OCSF v1.3.0 Mapping

| Signal | Source | OCSF v1.3.0 Class | Key Fields Populated |
|---|---|---|---|
| `euc.ai_access` | Windows ETW / Linux and macOS IP-cache | `4003` **DNS Activity** | `query.hostname`, `dst_endpoint.hostname`, `actor.process.name` |
| `euc.local_inference` | `gopsutil` port sampler (`11434`, `1234`, `8000`) | `4001` **Network Activity** | `dst_endpoint.ip`, `dst_endpoint.port`, `actor.process.name` |
| `mcp.*` / `agent.*` | OTLP `/v1/traces` (`mcp.method.name`, `execute_tool`) | `6003` **API Activity** | `api.operation`, `api.service.name`, `api.request.uid` |
| `llm.*` | OTLP `/v1/traces` (`gen_ai.*`) / SDK gRPC | `4002` **HTTP Activity** | `http_request.http_method`, `http_request.url`, `http_response.code` |

```mermaid
flowchart LR
    B["Signal Batch"] --> D["Dispatcher"]
    D -->|SIEM Reachable| OK["Deliver to SIEM"]
    D -->|Delivery Error| WAL["OnFailure -> Disk WAL (wal-*.seg)"]
    WAL -->|Background Reconnect + 5s Drain| D
```

See **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)** for the full layer-by-layer OCSF table, Elastic ECS field projection, Syslog CEF extensions, and security posture.

---

## Platform & SIEM Capabilities

| Capability | Windows | Linux | macOS |
|---|---|---|---|
| **Cloud AI detection** (Copilot, Claude, Cursor, Gemini, …) | ✅ ETW DNS-Client | ✅ DNS IP-cache + `gopsutil` | ⚠️ Not for other users' apps |
| **Local inference detection** (Ollama, LM Studio, vLLM) | ✅ `gopsutil` | ✅ `gopsutil` | ⚠️ Not for other users' apps |
| **Process attribution** | ✅ PID lookup | ⚠️ Usually blank for other users' processes | ⚠️ Same as detection |
| **OTel GenAI & MCP telemetry** (`POST /v1/traces`) | ✅ | ✅ | ✅ |
| **SIEM outputs (WAL-buffered)** | Kafka, Splunk HEC, Elastic, Syslog | Kafka, Splunk HEC, Elastic, Syslog | Kafka, Splunk HEC, Elastic, Syslog |
| **Release packages** | `.zip` + `.msi` | `.tar.gz`, `.deb`, `.rpm` | `.tar.gz` + `.pkg` (unsigned) |
| **Supply-chain provenance** | `cosign` + SLSA | `cosign` + SLSA | `cosign` + SLSA |

### How this is tested

Every release installs the Windows MSI, the Linux `.deb` and the Intel macOS `.pkg` on a
clean machine, then checks that the service is healthy and saves events to disk while
its output is down. The Linux and macOS checks also try to detect AI use by another
user. The `.rpm`, the Arm packages and upgrades from older versions are built but not
install-tested.

### Current Limitations (Transparent Status)

- **macOS detection:** the packaged service runs as `_argus-agent`, and macOS does not show it other users' connections. In our install test it detected neither cloud AI nor local models used by another account. OTLP telemetry works.
- **Linux eBPF is not active:** the shipped eBPF program is a placeholder, so the agent logs a warning, reports `argus_euc_degraded 1`, and polls the connection table every 2 seconds instead. Very short connections can be missed.
- **Linux cloud detection matches IP addresses:** it compares connections with the addresses of known AI hosts, so services behind a shared CDN can be missed or misnamed. The more precise DNS sniffer needs `CAP_NET_RAW`, which the package does not grant.
- **Unsigned Windows MSI & macOS `.pkg`:** Artifacts carry Sigstore `cosign` keyless signatures and SLSA build provenance, but do not yet have Authenticode or Apple Developer ID notarization certificates. Expect SmartScreen on Windows or Gatekeeper on macOS Finder double-click (CLI install on macOS works cleanly via `sudo installer -pkg ... -target /`).
- **macOS `NEDNSProxyProvider`:** Deferred because it requires a paid Apple Developer Network Extension entitlement and MDM distribution; macOS uses the no-root `dnsCache` + `gopsutil` collector instead.
- **ArgusXDR companion mode:** Tested against an in-process mock XDR server (`internal/agent/xdr_integration_test.go`); not yet validated against a live ArgusXDR deployment.
- **Fleet scale:** Not yet load-tested at large enterprise fleet scale.

---

## Installation

Download the latest release assets from **[Releases](https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases)**.

### Windows (MSI)

Use the `x86_64` MSI on Intel and AMD PCs. Windows on Arm has a `.zip` only for now.

```powershell
# Interactive or silent (MDM / Intune):
msiexec /i argus-agent_<version>_windows_x86_64.msi /quiet
```

- **Upgrading from 1.1.1 or 1.2.0:** see the [1.3.1 notes](CHANGELOG.md) if the service does not start.
- Installs to `C:\Program Files\ArgusSDK\argus-agent.exe` and registers the `argus-agent` Windows service (`local` mode by default).
- Config: `C:\ProgramData\argus-agent\agent.yaml` (preserved on upgrade; ACL-restricted to `Administrators`/`SYSTEM` write).
- Apply changes: `Restart-Service argus-agent`.

### Linux (`.deb` / `.rpm` + systemd)

```bash
# Debian / Ubuntu
sudo dpkg -i argus-agent_<version>_linux_x86_64.deb

# RHEL / Fedora / Rocky
sudo rpm -Uvh argus-agent_<version>_linux_x86_64.rpm
```

- Installs `/usr/bin/argus-agent`, creates unprivileged `argus-agent` user, and starts `argus-agent.service` with `NoNewPrivileges=true`.
- Config: `/etc/argus-agent/agent.yaml`.
- Apply changes: `sudo systemctl restart argus-agent` (or `sudo systemctl reload argus-agent` for bounded SIGHUP hot-reload of EUC watch lists and log level).

### macOS (`.pkg` or `.tar.gz`)

```bash
# Option 1: .pkg installer (CLI bypasses Finder Gatekeeper prompt)
sudo installer -pkg argus-agent_<version>_macos_arm64.pkg -target /

# Option 2: .tar.gz archive
tar -xzf argus-agent_<version>_macos_arm64.tar.gz
sudo ./packaging/macos/install.sh
sudo launchctl load -w /Library/LaunchDaemons/org.kairos-foundation.argus-agent.plist
```

- Config: `/etc/argus-agent/agent.yaml`. Runs under dedicated `_argus-agent` user.
- See the macOS detection limit [above](#current-limitations-transparent-status).

### Docker & Kubernetes

```bash
docker build -t argus-agent:latest -f Dockerfile .
kubectl apply -f deploy/kubernetes/deployment.yaml
```

---

## OTLP GenAI & MCP Quickstart

Enable the OTLP/HTTP receiver in `agent.yaml` (enabled by default in `agent.default.yaml`):

```yaml
ingest:
  listen:
    grpc: "127.0.0.1:5002"
    otlp: "127.0.0.1:4318"
```

Point any OpenTelemetry GenAI / MCP SDK or collector (e.g. OpenLLMetry, OpenLIT, Claude/MCP instrumentation) using OTLP/HTTP JSON:

```bash
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/json
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:4318/v1/traces
```

---

## Configuration

See **[docs/CONFIGURATION.md](docs/CONFIGURATION.md)** and **[config/agent.example.yaml](config/agent.example.yaml)** for the complete YAML schema, `${ARGUS_SDK_*}` secret expansion, TLS 1.3 settings, and SIEM output examples (Kafka, Splunk HEC, Elasticsearch, Syslog, ArgusXDR).

---

## Repository Layout

```text
├── cmd/argus-agent/       # Agent CLI & Windows service entrypoint
├── config/                # Default & example YAML configurations
├── deploy/kubernetes/     # Kubernetes deployment manifests
├── docs/                  # Architecture, configuration, releasing & assets
├── gen/go/sdk/v1/         # Generated protobuf/gRPC Go bindings
├── internal/              # Core agent, collectors (euc/llm/otlp), OCSF, WAL, connectors
├── packaging/             # OS installers (linux/{nfpm,systemd}, macos, windows)
├── pkg/signal/            # Public Go signal types
├── proto/sdk/v1/          # SDKIngestService protobuf definition
├── test/llmsignal/        # Local Ollama/vLLM test suite
└── testdata/dryrun/       # Sample signal fixtures
```

---

## Documentation

| Document | Purpose |
|---|---|
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Deep-dive on collectors, OCSF v1.3.0 mapping, WAL recovery, and metrics |
| [docs/CONFIGURATION.md](docs/CONFIGURATION.md) | Full YAML reference, `${VAR}` secret injection, and SIEM output keys |
| [docs/RELEASING.md](docs/RELEASING.md) | Release process, cosign verification, and Homebrew tap notes |
| [CHANGELOG.md](CHANGELOG.md) | Version history |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Local development, `go test -race`, and PR guidelines |
| [SECURITY.md](SECURITY.md) | Vulnerability reporting and security posture |

## License

ArgusSDK is licensed under the [Apache License 2.0](LICENSE). © 2026 Kairos Foundation.
