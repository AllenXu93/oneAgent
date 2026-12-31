#!/bin/sh
# Usage: bundle-assistant.sh darwin arm64 /.../Resources
# The build machine needs Node/npm. The target machine needs neither.
set -eu
cd "$(dirname "$0")/../agent-bot"
os=$1
arch=$2
dest=$3
case "$dest" in /*) ;; *) dest="$PWD/$dest";; esac
case "$arch" in amd64) arch=x64;; esac
case "$os-$arch" in
 darwin-arm64) sum=a1a54f46a750d2523d628d924aab61758a51c9dad3e0238beb14141be9615dd3;;
 darwin-x64) sum=f2879eb810e25993a0578e5d878930266fd2eafcffe9f2839b3d8db354d4879e;;
 linux-arm64) sum=f44740cd218de8127f1c44c41510a3a740fa5c9c8d1cdce1c3bedada79f3cde7;;
 linux-x64) sum=dbf5b8665dec15e59e6359a517fefb47b23fdb9152d8def975b9bca3dfc6d355;;
 *) exit 2;;
esac
version=v24.14.0
cache=${XDG_CACHE_HOME:-"$HOME/.cache"}/oneagent
mkdir -p "$cache"
name=node-$version-$os-$arch
archive="$cache/$name.tar.gz"
tmp=$(mktemp -d "$cache/assistant.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
if [ ! -f "$archive" ]; then
 curl --retry 3 -fsSL "https://nodejs.org/dist/$version/$name.tar.gz" -o "$tmp/node.tar.gz"
 mv "$tmp/node.tar.gz" "$archive"
fi
printf '%s  %s\n' "$sum" "$archive" | shasum -a 256 -c -
tar -xzf "$archive" -C "$tmp" "$name/bin/node" "$name/LICENSE"
# Build from the lockfile in isolation. Never include user config or a database.
cp package*.json "$tmp/"
cp -R src skills "$tmp/"
(cd "$tmp" && npm ci --no-audit --no-fund --ignore-scripts)
out="$dest/assistant"
mkdir -p "$out/src" "$out/skills/oneagent"
cp skills/oneagent/SKILL.md "$out/skills/oneagent/"
(cd "$tmp" && node_modules/.bin/esbuild src/main.js --metafile=inputs.json --bundle --platform=node --format=esm --target=node24 \
 '--banner:js=import { createRequire as bundleRequire } from "node:module";const require=bundleRequire(import.meta.url);' \
 --outfile="$out/src/main.mjs")
cp "$tmp/$name/LICENSE" "$out/LICENSE.node"
node ../desktop/assistant-notices.mjs "$tmp" "$out/THIRD_PARTY_NOTICES.txt"
install -m755 "$tmp/$name/bin/node" "$out/node"
printf '%s\n' "assistant.v1 $version $os-$arch" > "$out/version"
