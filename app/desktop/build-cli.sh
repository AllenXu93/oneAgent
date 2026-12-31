#!/bin/sh
set -eu

cd "$(dirname "$0")/../.."
resources=app/desktop/resources
stage=$(mktemp -d "$resources/.oneagent.XXXXXX")
trap 'rm -rf "$stage"' EXIT

# MyGo selects the matching resource directory and combines both for a universal app.
for arch in arm64 amd64; do
    CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -o "$stage/$arch" ./cmd/oneagent
done
for arch in arm64 amd64; do
    dest="$resources/darwin-$arch/bin"
    mkdir -p "$dest"
    mv -f "$stage/$arch" "$dest/oneagent"
    cp LICENSE "$resources/darwin-$arch/LICENSE.oneAgent"
    sh app/desktop/bundle-assistant.sh darwin "$arch" "$PWD/$resources/darwin-$arch"
done
