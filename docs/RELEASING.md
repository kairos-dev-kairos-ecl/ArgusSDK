# Releasing

Releases are fully automated by [GoReleaser](https://goreleaser.com) via the
`release` GitHub Actions workflow. Pushing a semver tag builds and
signs everything, then leaves a **draft** release for you to review and publish.

```bash
git tag v1.3.1
git push origin v1.3.1
```

## Rehearse first

Pushing a `release-rehearsal/**` branch runs the same workflow without signing,
attesting or creating a release. It installs and tests the MSI, `.deb` and
`.pkg`, and leaves every package as a workflow artifact:

```bash
git push origin HEAD:release-rehearsal/v1.3.1
```

A rehearsal does not exercise cosign, provenance or the upload to the release.

If GitHub has no Mac free, it cancels the `macos-installer` job. Re-run the failed
job from the Actions page; the other packages are kept.

## What gets produced

| Artifact | Platforms |
|---|---|
| `.msi` installer (+ cosign `.sig`/`.pem`) | Windows x86_64 |
| `.zip` archive | Windows x86_64, arm64 |
| `.deb` / `.rpm` packages (systemd unit + default config + service user) | Linux x86_64, arm64 |
| `.pkg` installer, no Apple signature (+ cosign `.sig`/`.pem`) | macOS arm64 |
| `.tar.gz` archives (macOS one includes the install scripts) | Linux x86_64, arm64; macOS arm64 |
| `checksums.txt` (+ cosign `.sig`/`.pem`) | archives, `.deb`, `.rpm` |

No container image is published; build one from the `Dockerfile` if you need it.

The GitHub Release is created as a **draft** so you can review artifacts before
publishing.

## Trust stack (free — no certificates, no secrets)

The release is verifiable out of the box using Sigstore and GitHub OIDC. There
is **nothing to configure** — these run on the workflow's own identity.

- **cosign keyless signatures** over `checksums.txt`, the `.msi` and each `.pkg`.
  Verify a download:
  ```bash
  cosign verify-blob \
    --certificate checksums.txt.pem \
    --signature checksums.txt.sig \
    --certificate-identity-regexp 'https://github.com/kairos-dev-kairos-ecl/ArgusSDK/.*' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    checksums.txt
  ```
- **SLSA build provenance** for the archives, `.deb`, `.rpm` and `checksums.txt`
  (not yet the `.msi` and `.pkg`; verify those with their cosign signature):
  ```bash
  gh attestation verify argus-agent_1.3.1_linux_x86_64.tar.gz \
    --repo kairos-dev-kairos-ecl/ArgusSDK
  ```

Provenance cryptographically ties each binary to this exact source commit and
build workflow — stronger integrity assurance than a paid code-signing cert,
which only suppresses OS GUI warnings and says nothing about the contents.

Local validation without any of this:
```bash
goreleaser check                                              # validate config
goreleaser release --snapshot --clean --skip=publish,sign
```

## Homebrew tap (free, optional)

`brew`-installed CLI binaries are not Gatekeeper-quarantined, so a tap is the
zero-cost way to ship to macOS without notarization. It is not configured yet. To
add it:

1. Create the repo `kairos-dev-kairos-ecl/homebrew-tap`.
2. Add a PAT secret `HOMEBREW_TAP_GITHUB_TOKEN` (repo scope).
3. Add a Homebrew section to `.goreleaser.yaml` that points at the tap and uses
   that token.

Then `brew install kairos-dev-kairos-ecl/tap/argus-agent` works.

## Optional: paid OS code signing (later)

Only needed to remove SmartScreen/Gatekeeper warnings for double-click
installs — not required for a functional, verifiable release.

- **Windows Authenticode** — apply to the [SignPath Foundation](https://signpath.org)
  free OSS program, or use a cloud HSM (Azure Trusted Signing, DigiCert
  KeyLocker, SSL.com eSigner). Add a signing step to the release workflow per the
  provider's action/CLI.
- **macOS Developer ID + notarization** — requires an Apple Developer membership
  ($99/yr); re-add a GoReleaser `notarize.macos` block fed by an exported `.p12`
  and an App Store Connect API key.

## Versioning

The version is injected at build time via `-ldflags "-X main.version=<tag>"`
and surfaced by `argus-agent --version`. Follow [SemVer](https://semver.org);
update `CHANGELOG.md` before tagging.
