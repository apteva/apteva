#!/usr/bin/env bash
# Exercise the published npm lifecycle offline with tiny release archives.
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export APTEVA_HOME="$work/Apteva home"
export npm_config_cache="$work/npm-cache"
export COPYFILE_DISABLE=1
mkdir -p "$work/cli/scripts" "$work/native" "$APTEVA_HOME/releases" "$work/client"
cp package.json cli.js install.js "$work/cli/"
cp scripts/npm-manifest.js "$work/cli/scripts/"
cd "$work/cli"
version=$(node -p "require('./package.json').version")
bins=(apteva apteva-server apteva-core apteva-mcp-runner apteva-host)
for bin in "${bins[@]}"; do
  printf '#!/bin/sh\necho "%s ok"\n' "$bin" > "$work/native/$bin"
  chmod +x "$work/native/$bin"
done
for platform in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do
  tar -czf "$APTEVA_HOME/releases/apteva-$version-$platform.tar.gz" -C "$work/native" "${bins[@]}"
done
node scripts/npm-manifest.js "$APTEVA_HOME/releases"
npm pack --silent --offline
cd "$work/client"
mkdir -p "$APTEVA_HOME/versions/$version"
cp "$work/native/apteva" "$APTEVA_HOME/versions/$version/"
npm install --offline --no-audit --no-fund "$work/cli/apteva-$version.tgz"
test "$(node_modules/.bin/apteva version)" = 'apteva ok'
for bin in "${bins[@]}"; do
  test "$("$APTEVA_HOME/bin/$bin")" = "$bin ok"
done
