#!/bin/sh
set -eu

version=${1:?pass a release tag, such as v0.1.0}
printf '%s\n' "$version" | grep -Exq 'v[0-9]+\.[0-9]+\.[0-9]+'
go run ./cmd/build -version "$version"
for installer in install.sh install.ps1; do
  sed "s/@VERSION@/$version/g" "installer/$installer" > "dist/$installer"
done
cp openwrt/subscribemanager-agent.init dist
chmod +x dist/install.sh dist/subscribemanager-agent.init
(
  cd dist
  sha256sum subscribemanager-agent-* subscribemanager-agent.init > SHA256SUMS
  tar czf agent-artifacts.tar.gz manifest.json SHA256SUMS install.sh install.ps1 \
    subscribemanager-agent-* subscribemanager-agent.init
)
