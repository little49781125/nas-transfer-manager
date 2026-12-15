#!/bin/sh
# Disposable two-node demo; existing NAS/data directories are never used.
set -eu
cd "$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)"
command -v go >/dev/null 2>&1 || { echo 'Install Go 1.26 or newer first.' >&2; exit 1; }
ntm_demo_bin=$(mktemp -d "${TMPDIR:-/tmp}/ntm-demo-bin.XXXXXXXX")
trap 'rm -f -- "$ntm_demo_bin/ntm" "$ntm_demo_bin/ntm-demo"; rmdir -- "$ntm_demo_bin"' EXIT HUP INT TERM
go build -trimpath -o "$ntm_demo_bin/ntm" ./cmd/ntm
go build -trimpath -o "$ntm_demo_bin/ntm-demo" ./cmd/ntm-demo
"$ntm_demo_bin/ntm-demo" -binary "$ntm_demo_bin/ntm" "$@"
