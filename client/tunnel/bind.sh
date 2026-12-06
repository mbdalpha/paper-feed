#!/bin/sh
set -eu
cd "$(dirname "$0")"
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/" golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
PATH="$bin:$JAVA_HOME/bin:$PATH" gomobile bind \
  -target="$2" -androidapi=26 \
  -javapkg=dev.paperfeed.go -trimpath \
  -ldflags='-s -w -extldflags "-Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384"' \
  -o "$1" .
