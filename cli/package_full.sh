#!/usr/bin/env sh
set -eu
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo 'Usage: cli/package_full.sh BUILT_LITE_DIST OUTPUT_DIR [development|stable]' >&2
  exit 2
fi
src="$1"; out="$2"; channel="${3:-development}"
repo="$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)"
case "$src" in /*);; *) src="$PWD/$src";; esac
case "$out" in /*);; *) out="$PWD/$out";; esac
mkdir -p "$out"
python3 "$repo/scripts/package_cli_assets.py" "$src" "$repo/cli/ui-assets.zip"
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    name="zashboard-full-$os-$arch"
    ext=; [ "$os" != windows ] || ext=.exe
    GOOS="$os" GOARCH="$arch" ZASHBOARD_FULL=1 "$repo/cli/build.sh" "$out/$name$ext" "$channel"
  done
done
