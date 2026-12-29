#!/usr/bin/env sh
set -eu
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo 'Usage: cli/build.sh OUTPUT [development|stable]' >&2
  exit 2
fi
output="$1"
case "$output" in /*) ;; *) output="$PWD/$output";; esac
channel="${2:-development}"
case "$channel" in development|stable) ;; *) echo 'Invalid build channel' >&2; exit 2;; esac
cd "$(dirname "$0")"
version="$("${PYTHON:-python3}" -c 'import json; print(json.load(open("../package.json", encoding="utf-8"))["version"])')"
commit="$(git rev-parse HEAD)"
if [ "$channel" = stable ] && [ -n "$(git status --porcelain --untracked-files=normal)" ]; then
  echo 'Stable builds require a clean worktree' >&2
  exit 1
fi
tags=
size_flags=
if [ "${ZASHBOARD_FULL:-0}" = 1 ]; then
  test -f ui-assets.zip || { echo 'Generate cli/ui-assets.zip first with scripts/package_cli_assets.py' >&2; exit 1; }
  tags=full
  size_flags="-s -w"
fi
CGO_ENABLED=0 go build -tags="$tags" -trimpath -ldflags "$size_flags -X main.buildVersion=$version -X main.buildCommit=$commit -X main.buildChannel=$channel" -o "$output" .
