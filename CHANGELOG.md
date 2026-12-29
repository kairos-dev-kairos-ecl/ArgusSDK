# Changelog

All notable changes to ArgusSDK are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed
- **The macOS service now runs as root, and detection works.** As `_argus-agent` it
  could see only its own connections and detected nothing. It now finds cloud AI and
  local model use by any account, with the app name.
- The macOS program moved to `/Library/ArgusSDK`, which only root can change.
  `/usr/local/bin/argus-agent` is now a link to it.

### Removed
- **Intel Mac packages.** macOS builds are for Apple silicon only, and the installers
  stop with a message on Intel Macs.

### Upgrading on macOS
The unused `_argus-agent` account from 1.3.1 is left in place. To remove it:
`sudo dscl . -delete /Users/_argus-agent`.

## [1.3.1] — 2026-12-29

First published build of the 1.3 series; includes everything under 1.3.0 below.

### Fixed
- **The Windows MSI installs and starts again.** The installer wrote the log path
  into `agent.yaml` in double quotes, where `\l` is an invalid YAML escape. The
  agent exited on every start, so setup hung and then reported insufficient
  privileges. The 1.1.1 and 1.2.0 installers contain the same line.
- **The Linux and macOS packages start.** Their config file was readable by root
  only, but the service runs as its own user.
- **The disk buffer works with the default config.** No buffer folder was set, so
  events were lost while an output was down. It now defaults to
  `/var/lib/argus-agent/buffer` or `C:\ProgramData\argus-agent\buffer`.
- **A broken or unreadable config file is no longer ignored.** The agent now stops
  and names the file, and on Windows reports startup failures to the Application event
  log. A missing file is still tolerated.
- macOS helper files no longer ship in the Windows and Linux archives.

### Changed
- **Release files are renamed:** `x86_64` instead of `amd64`, and `macos` instead
  of `darwin`. Update any download scripts.
- The release workflow now installs the MSI, `.deb` and Intel macOS `.pkg` and checks
  the service and disk buffer. CI does the same for the MSI on every push.
- Releases can be rehearsed without publishing. See
  [docs/RELEASING.md](docs/RELEASING.md).

### Known limitations
- **macOS:** the packaged service cannot see other users' connections, so it does not
  detect their AI tools. OTLP telemetry works.
- **Linux:** the eBPF program is a placeholder and never loads. Detection polls the
  connection table instead, and process names are usually blank.

### Upgrading on Windows from 1.1.1 or 1.2.0
The installer keeps an existing `agent.yaml`, which may still contain the broken
line. If the service does not start, change the `file:` line under `logging:` to
use single quotes: `file: 'C:\ProgramData\argus-agent\logs\agent.log'`.

## [1.3.0] — 2026-12-25 (not published)

Tagged, but never published because its installers did not work.

### Added
- **OpenTelemetry GenAI and MCP spans** over OTLP/HTTP JSON (`POST /v1/traces`),
  listening on `127.0.0.1:4318` in the default config.
- **Cloud-AI detection by name on Linux and macOS.** Both match
  connections against a cache of AI-service addresses; Linux can also sniff DNS if
  given `CAP_NET_RAW`. See the 1.3.1 limitations.
- **Linux and macOS packages are back:** `.deb`, `.rpm`, `.tar.gz`, and an unsigned
  macOS `.pkg`.
- Metrics for the disk buffer and for degraded endpoint detection.
- Syslog RFC 5424 headers (`rfc5424`), Kafka compression codecs, more Elastic ECS
  fields, and `${VAR}` expansion for secrets in `auth` settings.

### Changed
- **OCSF event classes changed; update SIEM rules that filter on `class_uid`.**
  `euc.ai_access` is now DNS Activity (4003) and `euc.local_inference` is now
  Network Activity (4001). `http_request` uses `http_method` and a `url` object,
  and `metadata.logged_time` is now Unix milliseconds.
- `/readyz` now reports not ready when an output is unhealthy.
- Splunk HEC sends the raw signal when `ocsf` is off for that output.

### Fixed
- Failed deliveries are written to the disk buffer for retry, and an output that is
  unreachable at startup no longer stops the agent.
- Reloading the config updates the live watch list and keeps the built-in catalog.
- Repeated local-inference detections on Windows are de-duplicated and include the
  process name.

## [1.2.0] — 2026-06-14

Honesty-first repositioning. No functional code change — this scopes the public
release to what is actually verified.

### Changed
- Rewrote the README to lead with the problem (the gap), state a per-platform
  **verified-vs-unverified capability matrix**, list explicitly what the product
  **cannot do yet**, add a roadmap, and invite contributions via PRs.

### Removed (from published releases)
- **Linux (`.deb`/`.rpm`), macOS, and the container image are no longer
  published.** Their detection paths are unverified, so shipping them would imply
  coverage that doesn't exist. Releases now ship **Windows only** (MSI + zip +
  cosign-signed checksums + SLSA provenance). The Linux/macOS build and packaging
  assets remain in-tree (`packaging/`, `deploy/`) for contributors and CI
  cross-compile testing.

## [1.1.1] — 2026-06-14

### Fixed
- **Windows cloud-AI detection now actually works.** 1.1.0 shipped the DNS
  capture non-functional: the handler only accepted ETW DNS-Client event 3008,
  which does not carry a usable `QueryName` on current Windows builds, so every
  query was dropped. It now matches event **3006** (query issued) and dedups
  repeat lookups. Verified live end-to-end: the agent detected `claude.exe`
  reaching `api.anthropic.com` (with process attribution) and forwarded it as an
  OCSF `euc.ai_access` event to Kafka.
- **EUC collector logs were silently discarded.** The Windows collector logs via
  `zap.L()` (global logger), which was never initialized, so ETW warnings and
  degradation were invisible. The agent now installs the configured logger as the
  global one.
- **MSI installer log path.** The installer wrote `logging.file` under the wrong
  YAML section, so file logging never activated; it is now placed under
  `logging:` correctly.

## [1.1.0] — 2026-06-14

### Added
- **Cloud-AI tool detection (Windows).** The EUC collector now captures DNS
  queries via the `Microsoft-Windows-DNS-Client` ETW provider and matches the
  hostname against the watch list — so it detects cloud AI tools (GitHub Copilot,
  Cursor, Windsurf/Codeium, Claude, ChatGPT, Gemini, etc.) by name. Previously
  only local inference runtimes were reliably detected, because the connect-event
  path only saw destination IPs, which never match a hostname list. (Linux eBPF
  DNS and macOS NE DNS-proxy capture are the next platform increments.)
- **Built-in AI-endpoint catalog** of common AI services, always active and
  unioned with any operator-configured `ingest.euc.ai_endpoints`.
- **File logging** (`logging.file`) with size/age rotation, written in addition
  to stdout — so a deployed service (which has no console) is observable on disk.
  The Windows installer points it at `C:\ProgramData\argus-agent\logs\agent.log`.

### Fixed
- **Output delivery for named connectors.** Connectors were registered under
  their type name (e.g. `kafka`) while the dispatcher routes by the configured
  output name (e.g. `kafka-prod`); any output whose name differed from its type
  silently received no batches ("connector not found"). The factory now keys each
  connector by its configured output name. Found via an end-to-end Kafka smoke
  test; covered by a new regression test. (Unit/integration tests missed it
  because they exercised `Send()` directly, bypassing name-based routing — and
  the prior factory tests asserted the buggy behavior.)

## [1.0.0] — 2026-06-13

First public release. ArgusSDK is a standalone, config-driven signal collection
and forwarding agent for LLM applications and enterprise endpoints.

### Added

**Signal pipeline**
- gRPC ingest listener for the Python/TypeScript instrumentation libraries
  (TCP and optional Unix socket).
- Fan-out dispatcher delivering each batch to all healthy output connectors via
  a fixed worker pool, with per-batch delivery accounting.
- WAL-backed local buffer: signals are persisted to a write-ahead log during
  output outages and drained in order on reconnect with exponential backoff and
  jitter. Survives agent restarts (at-least-once delivery).

**Output connectors**
- `argusxdr` — native `ArgusSignal` protobuf (Mode 1, no translation).
- `kafka`, `splunk_hec`, `elastic`, `syslog` — external/SIEM outputs.
- OCSF v1.3 translation (Mode 2): set `ocsf: true` on a connector to emit OCSF
  instead of the native proto. Mapping lives entirely in the agent.

**XDR Mode-1 identity**
- EDR-pattern registration: Group ID + one-time Install Token are exchanged for
  a server-assigned Instance ID over TLS 1.3; the install token is consumed and
  invalidated after first use.
- Instance ID + rotating credential are persisted to an AES-256-GCM encrypted
  `agent-state.json` and reloaded on restart. Credentials are never written in
  plaintext; identity is never self-reported.
- Automatic credential refresh.

**EUC — Shadow AI observability**
- OS-level collector detecting access to configured AI endpoints and local
  inference ports (Ollama, LM Studio, vLLM), driven entirely by config.
- Linux: eBPF kprobe observer (`cilium/ebpf`, precompiled, no cgo) with a
  gopsutil local-port sampler; degrades gracefully without `CAP_BPF`.
- Windows: ETW Kernel-Network provider observer.
- macOS: no-root established-connection sampler (full Network Extension
  deferred — it is not distributable as a `go install` CLI).
- Low-privilege contract: no process enumeration, file monitoring, full packet
  capture, or payload inspection.

**Operability**
- Single observability HTTP server exposing `/healthz`, `/readyz`, and
  Prometheus-format `/metrics` (dispatcher counters).
- Bounded SIGHUP hot-reload: re-applies the EUC watch list and log level without
  a restart. Transport, auth, and output topology require a restart by design.
- Installers ship a safe local-mode default config (`config/agent.default.yaml`)
  so the service starts immediately with no credentials; the full remote/XDR
  reference (`config/agent.example.yaml`) is shipped alongside. The Windows
  service backgrounds startup so a slow/misconfigured endpoint can never block
  the SCM start. Config is validated by a drift-guard test.
- `argus-agent --version` reports the build version.

**Packaging & distribution**
- Native installable service for every platform:
  - **Linux** — `.deb`/`.rpm` packages that install a systemd unit, a default
    config, and a dedicated unprivileged `argus-agent` service user.
  - **Windows** — an **MSI installer** that registers and auto-starts the
    `argus-agent` service and drops a default config; silently installable for
    MDM/Intune (`msiexec /i … /quiet`). The `argus-agent service ...`
    subcommands remain for manual setups.
  - **macOS** — launchd plist with `install.sh`/`uninstall.sh` helpers.
- Distroless static container image (`ghcr.io/kairos-dev-kairos-ecl/argus-agent`)
  and a reference Kubernetes manifest.
- Automated releases via GoReleaser: cross-platform binaries, packages, archives,
  and a multi-arch container image, published on tag.
- Supply-chain trust with zero cost or secrets: Sigstore **cosign keyless**
  signatures over the checksums and container image, plus **SLSA build-provenance
  attestations** for every artifact (verifiable with `cosign verify-blob` and
  `gh attestation verify`). See [docs/RELEASING.md](docs/RELEASING.md).

### Security
- TLS 1.3 enforced for remote mode (no downgrade path exposed).
- Encrypted-at-rest agent state (AES-256-GCM).
- Runs as a non-root user in the container image.

[1.3.1]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases/tag/v1.3.1
[1.3.0]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/tree/v1.3.0
[1.2.0]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases/tag/v1.2.0
[1.1.1]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases/tag/v1.1.1
[1.1.0]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases/tag/v1.1.0
[1.0.0]: https://github.com/kairos-dev-kairos-ecl/ArgusSDK/releases/tag/v1.0.0
