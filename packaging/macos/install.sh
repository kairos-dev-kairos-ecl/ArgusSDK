#!/bin/sh
# Install argus-agent as a macOS launchd daemon.
# Run from the extracted release archive: sudo ./install.sh
set -e

# Not /usr/local/bin: Homebrew can make that user-writable, and this runs as root.
PREFIX=/Library/ArgusSDK
CONFDIR=/etc/argus-agent
PLIST=/Library/LaunchDaemons/org.kairos-foundation.argus-agent.plist

if [ "$(id -u)" -ne 0 ]; then
    echo "install.sh must be run as root (use sudo)" >&2
    exit 1
fi

if [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" != 1 ]; then
    echo "argus-agent needs a Mac with Apple silicon" >&2
    exit 1
fi

# Paths are relative to the extracted release archive root.
install -d -o root -g wheel -m 0755 "$PREFIX"
install -o root -g wheel -m 0755 argus-agent "$PREFIX/argus-agent"
mkdir -p /usr/local/bin
ln -sf "$PREFIX/argus-agent" /usr/local/bin/argus-agent

mkdir -p "$CONFDIR"
if [ ! -f "$CONFDIR/agent.yaml" ]; then
    install -m 0644 config/agent.default.yaml "$CONFDIR/agent.yaml"
    echo "Installed default config to $CONFDIR/agent.yaml (local mode; edit to configure outputs)."
fi
# Full remote/XDR reference for operators.
install -m 0644 config/agent.example.yaml "$CONFDIR/agent.example.yaml"

# The daemon runs as root. Also resets ownership left by versions up to 1.3.1,
# which ran as _argus-agent.
mkdir -p /var/lib/argus-agent /var/log/argus-agent
chown -R root:wheel "$CONFDIR" /var/lib/argus-agent /var/log/argus-agent
chmod 0700 /var/lib/argus-agent
chmod 0600 "$CONFDIR/agent.yaml"

install -m 0644 packaging/macos/org.kairos-foundation.argus-agent.plist "$PLIST"

echo "Installed. Edit $CONFDIR/agent.yaml, then start with:"
echo "  sudo launchctl load -w $PLIST"
