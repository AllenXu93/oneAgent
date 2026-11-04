#!/usr/bin/env bash
# Runs scripts/smoke.sh for pi against a local fake model server, so no model quota is
# used and nothing touches your pi directory (PI_CODING_AGENT_DIR is a temporary one).
#
#   PI=/path/to/pi ONEAGENT_BIN=./oneagent scripts/smoke-pi.sh
#
# pi and node must be runnable: put node on PATH, or set PI to a pi that finds it.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/oa-pi.XXXXXX")
trap 'kill "${MODEL_PID:-}" 2>/dev/null; rm -rf "$WORK"' EXIT

(cd "$HERE/.." && go build -o "$WORK/fakemodel" ./scripts/fakemodel)
"$WORK/fakemodel" >"$WORK/url" &
MODEL_PID=$!
for _ in $(seq 1 50); do [ -s "$WORK/url" ] && break; sleep 0.1; done
URL=$(head -1 "$WORK/url")

mkdir -p "$WORK/agent" "$WORK/bin"
cat >"$WORK/agent/models.json" <<JSON
{"providers":{"fake":{"baseUrl":"$URL","api":"openai-completions","apiKey":"x","models":[{"id":"fake-model","name":"Fake","reasoning":false,"input":["text"],"contextWindow":32000,"maxTokens":4096}]}}}
JSON
[ -n "${PI:-}" ] && ln -sf "$PI" "$WORK/bin/pi"
export PATH="$WORK/bin:$PATH"
export PI_CODING_AGENT_DIR="$WORK/agent" PI_OFFLINE=1 PI_SKIP_VERSION_CHECK=1 PI_TELEMETRY=0
MODEL=fake/fake-model "$HERE/smoke.sh" pi
