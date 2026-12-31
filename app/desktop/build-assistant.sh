#!/bin/sh
# Build a side-by-side macOS bundle with its own agent-bot service module.
set -eu
bot=$(cd "${1:?path to agent-bot}" && pwd)
out=${2:?absolute output directory}
case "$out" in /*) ;; *) echo "Expected absolute output directory" >&2; exit 1 ;; esac
cd "$(dirname "$0")"
export GOTOOLCHAIN=auto
arch=$(uname -m)
if [ "$arch" = "x86_64" ]; then arch=amd64; fi
go tool mygo build -platform "darwin/$arch" -skip-dmg -skip-build-command -o "$out"
app="$out/darwin-$arch/oneAgent.app"
res="$app/Contents/Resources"
test -d "$res"
mkdir -p "$res/bin" "$res/assistant/skills/oneagent"
(cd ../.. && CGO_ENABLED=0 GOARCH="$arch" go build -trimpath -o "$res/bin/oneagent" ./cmd/oneagent)
CGO_ENABLED=0 GOARCH="$arch" go build -trimpath -o "$res/bin/oneagent-assistant" ./cmd/assistant
cp "$bot/skills/oneagent/SKILL.md" "$res/assistant/skills/oneagent/"
# Only executable code and the skill are packaged. No .env or config.json.
metadata=$(mktemp)
trap 'rm -f "$metadata"' EXIT
(cd "$bot" && "${ESBUILD:-esbuild}" src/main.js --metafile="$metadata" --bundle --platform=node --format=esm --target=node22 \
  '--banner:js=import { createRequire as createBundleRequire } from "node:module"; import { readFileSync as readBootstrap } from "node:fs"; const require=createBundleRequire(import.meta.url);process.env.ONEAGENT_TOKEN=readBootstrap(0,"utf8");' \
  --outfile="$res/assistant/src/main.mjs")
node assistant-notices.mjs "$bot" "$res/assistant/THIRD_PARTY_NOTICES.txt" "$metadata"
cp ../../LICENSE "$res/LICENSE.oneAgent"
plutil -replace CFBundleIdentifier -string com.allenxu.oneagent.desktop.assistant "$app/Contents/Info.plist"
plutil -replace CFBundleDisplayName -string "oneAgent 助理" "$app/Contents/Info.plist"
for bin in "$res/bin/oneagent" "$res/bin/oneagent-assistant" "$app"; do
  codesign --force --sign - "$bin"
done
codesign --verify --deep --strict "$app"
