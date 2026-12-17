#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# Build and pack URnetwork for OpenWrt as the nightly does (urnetwork/build
# all/run.sh, which attaches the packages to the release):
#
#   VERSION=<yyyy.m.d>-<code> OUT_DIR=<dir> scripts/build-release.sh [<goarch>...]
#
# For each CPU family (every one in scripts/openwrt-arches.sh unless named) it
# builds the static urnetwork binary (CGO_ENABLED=0, -trimpath, main.Version
# <version>, GOARM=7 on arm, softfloat on MIPS) into <dir>/bin/linux/<goarch>/,
# packs it with make-ipk.sh and make-apk.sh, and checks every file with
# check-packages.py. <dir> then holds:
#   urnetwork-openwrt-<version>-linux-<goarch>.tar.gz  the binary, LICENSE and
#                                         NOTICE, which the feed Makefile takes from
#                                         the release's feed-sources archive
#   urnetwork_<version>_<openwrt arch>.ipk  for opkg (OpenWrt 24.10 and older)
#   urnetwork_<version>_<openwrt arch>.apk  for apk (OpenWrt 25.12, snapshots)
#   bin/linux/<goarch>/urnetwork            the binaries, for checks
# Files of an earlier run with these names are replaced; nothing else in <dir>
# is touched. Needs Go, Docker (make-apk.sh) and python3.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"

: "${VERSION:?VERSION=<yyyy.m.d>-<code>}" "${OUT_DIR:?OUT_DIR=<dir>}"
if ! [[ "$VERSION" =~ ^[0-9]{4}\.[0-9]{1,2}\.[0-9]{1,2}-[0-9]+$ ]]; then
  echo "build-release: VERSION $VERSION is not <yyyy.m.d>-<code>" >&2
  exit 2
fi
goarches=("$@")
if [ "${#goarches[@]}" -eq 0 ]; then
  read -r -a goarches <<< "$OPENWRT_GOARCHES"
fi
for goarch in "${goarches[@]}"; do
  openwrt_arches "$goarch" >/dev/null || { echo "build-release: no OpenWrt build for GOARCH=$goarch" >&2; exit 2; }
done

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
rm -f "$OUT_DIR"/urnetwork-openwrt-*-linux-*.tar.gz "$OUT_DIR"/urnetwork_*.ipk "$OUT_DIR"/urnetwork_*.apk
rm -rf "${OUT_DIR:?}/bin"

for goarch in "${goarches[@]}"; do
  bin="$OUT_DIR/bin/linux/$goarch/urnetwork"
  mkdir -p "$(dirname "$bin")"
  echo "build-release: linux/$goarch"
  # every architecture variable is set here, so the caller's cannot change
  # what runs on a router (GOAMD64=v1 and GO386=sse2 are Go's defaults)
  # shellcheck disable=SC2046
  (cd "$here" && env CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" \
    GOARM= GOARM64= GOAMD64=v1 GO386=sse2 GOMIPS= GOMIPS64= $(openwrt_goenv "$goarch") \
    go build -trimpath -ldflags "-w -s -X main.Version=$VERSION" -o "$bin" ./cmd/urnetwork)
  VERSION="$VERSION" GOARCH="$goarch" BIN="$bin" OUT_DIR="$OUT_DIR" "$here/scripts/make-ipk.sh" >/dev/null
  VERSION="$VERSION" GOARCH="$goarch" BIN="$bin" OUT_DIR="$OUT_DIR" "$here/scripts/make-apk.sh" >/dev/null
done

python3 -B "$here/scripts/check-packages.py" "$OUT_DIR" "$VERSION" "${goarches[@]}"
