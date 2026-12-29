#!/bin/sh
# Checks an installed Linux or macOS package: the service is healthy, runs as the
# expected user, and buffers events to disk while its output is unreachable (the
# default config points at a port nobody listens on). Run as root on disposable
# CI machines, right after installing the package.
set -eu
user="$1"

fail() {
    echo "FAIL: $1" >&2
    ls -l /etc/argus-agent /var/lib/argus-agent >&2 || true
    if command -v journalctl >/dev/null 2>&1; then
        journalctl -u argus-agent --no-pager -n 40 >&2 || true
    else
        tail -n 40 /var/log/argus-agent/*.log >&2 || true
    fi
    exit 1
}

sleep 10 # catch a service that starts and then exits
curl -fsS -m 5 http://127.0.0.1:9090/healthz || fail "/healthz not answering"
[ -n "$(pgrep -u "$user" argus-agent)" ] || fail "agent is not running as $user"

now=$(date +%s)
curl -fsS -m 5 -H 'Content-Type: application/json' http://127.0.0.1:4318/v1/traces -d '{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"chat","startTimeUnixNano":"'"$now"'000000000","endTimeUnixNano":"'"$now"'000000000","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"chat"}}]}]}]}]}' ||
    fail "OTLP endpoint not answering"

i=0
until [ -n "$(find /var/lib/argus-agent/buffer -name 'wal-*.seg' -size +0 2>/dev/null)" ]; do
    i=$((i + 1))
    [ "$i" -lt 45 ] || fail "event was not buffered to disk"
    sleep 1
done
echo
echo "service health, user and disk buffer OK"

# AI use by another account must be detected: a local model port, and an open
# connection to a cloud AI host. The cloud check only reports, because it depends
# on the network; the app name only reports, because Linux usually cannot see it.
other="${SUDO_USER:-nobody}"
sudo -u "$other" python3 -m http.server 11434 --bind 127.0.0.1 >/dev/null 2>&1 &
(sleep 40 | sudo -u "$other" openssl s_client -connect api.openai.com:443 >/dev/null 2>&1) &
sleep 25
for text in euc.local_inference euc.ai_access openssl; do
    if grep -aqr "$text" /var/lib/argus-agent/buffer; then
        echo "DETECTION $text: seen"
    else
        echo "DETECTION $text: NOT seen"
        [ "$text" != euc.local_inference ] || fail "local model port not detected"
    fi
done
if [ "$(uname)" = Darwin ]; then
    ls -ldn /Library /Library/ArgusSDK /Library/ArgusSDK/argus-agent /etc/argus-agent/agent.yaml
    [ -z "$(find /Library/ArgusSDK \( ! -user root -o -perm -020 -o -perm -002 \))" ] ||
        fail "the root service's program can be changed by other users"
fi
pkill -f 'http.server 11434' || true
