#!/bin/sh
set -eu

output=${1:-target/armv7-unknown-linux-gnueabihf/release/plato-opds}
mkdir -p "$(dirname "$output")"

CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
	go build -trimpath -ldflags="-s -w" -o "$output" ./cmd/plato-opds
