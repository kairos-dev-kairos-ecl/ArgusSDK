#!/bin/sh
# Install argus-agent as a macOS launchd daemon.
# Run from the extracted release archive: sudo ./install.sh
set -e

PREFIX=/usr/local/bin
CONFDIR=/etc/argus-agent
PLIST=/Library/LaunchDaemons/org.kairos-foundation.argus-agent.plist

if [ "$(id -u)" -ne 0 ]; then
    echo "install.sh must be run as root (use sudo)" >&2
    exit 1
fi

# Paths are relative to the extracted release archive root.
install -m 0755 argus-agent "$PREFIX/argus-agent"

mkdir -p "$CONFDIR"
if [ ! -f "$CONFDIR/agent.yaml" ]; then
    install -m 0644 config/agent.default.yaml "$CONFDIR/agent.yaml"
    echo "Installed default config to $CONFDIR/agent.yaml (local mode; edit to configure outputs)."
fi
# Full remote/XDR reference for operators.
install -m 0644 config/agent.example.yaml "$CONFDIR/agent.example.yaml"

# Ensure dedicated unprivileged service user exists (matching launchd plist UserName).
if ! id -u _argus-agent >/dev/null 2>&1; then
    NEXT_UID=450
    while dscl . -list /Users UniqueID | awk '{print $2}' | grep -qx "$NEXT_UID"; do
        NEXT_UID=$((NEXT_UID + 1))
    done
    dscl . -create /Users/_argus-agent
    dscl . -create /Users/_argus-agent UserShell /usr/bin/false
    dscl . -create /Users/_argus-agent RealName "Argus SDK Agent"
    dscl . -create /Users/_argus-agent UniqueID "$NEXT_UID"
    dscl . -create /Users/_argus-agent PrimaryGroupID 20
    dscl . -create /Users/_argus-agent NFSHomeDirectory /var/lib/argus-agent
fi

mkdir -p /var/lib/argus-agent /var/log/argus-agent
chown -R _argus-agent:staff /var/lib/argus-agent /var/log/argus-agent
# The daemon runs as _argus-agent; nobody else needs to read credentials.
chown _argus-agent:wheel "$CONFDIR/agent.yaml"
chmod 0440 "$CONFDIR/agent.yaml"

install -m 0644 packaging/macos/org.kairos-foundation.argus-agent.plist "$PLIST"

echo "Installed. Edit $CONFDIR/agent.yaml, then start with:"
echo "  sudo launchctl load -w $PLIST"
