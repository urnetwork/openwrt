#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# The checks the nightly runs before it builds a release (urnetwork/build
# all/run.sh runs every top-level test.sh of the build workspace):
#
#   1. go vet and the unit tests, against the sibling checkouts of sdk,
#      connect, glog, quic-go, goidenticons and gvisor (the go.mod replaces);
#   2. the arm64 release, built and packed as the nightly packs every family
#      (scripts/build-release.sh): the feed tarball and an .ipk and an .apk for
#      each aarch64 architecture, checked by scripts/check-packages.py, which
#      also runs the binary on OpenWrt 25.12's userland in Docker;
#   3. scripts/update-feed.sh, which points the OpenWrt SDK package at a
#      release, against synthetic SHA256SUMS files (tests/update-feed.sh);
#   4. which systems install.sh runs on, against made-up roots
#      (tests/openwrt-firmware.sh).
#
# When the siblings have moved ahead of go.mod (a dependency update in sdk or
# connect), the checks use a tidied copy of go.mod and say so; the checkout is
# left as it is, and the release branch is tidied by the nightly.
# tests/openwrt-rootfs.sh, which installs the packages with opkg and apk and
# needs downloads.openwrt.org, is a separate, manual check.
#
# Needs Go, Docker and python3.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"
work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-test.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT

mkdir "$work/mod"
cp go.mod go.sum "$work/mod/"
if ! go mod tidy -modfile="$work/mod/go.mod" -diff >/dev/null 2>&1; then
  echo "test.sh: go.mod is behind the sibling checkouts; testing with a tidied copy (run go mod tidy and commit it)" >&2
  go mod tidy -modfile="$work/mod/go.mod"
fi
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modfile=$work/mod/go.mod"

go vet ./...
go test -count=1 ./...
tests/update-feed.sh
tests/openwrt-firmware.sh

# a synthetic version: <yyyy.m.d>-<code>
VERSION=2026.1.1-1000000000 OUT_DIR="$work/out" scripts/build-release.sh arm64
echo "openwrt: tests passed"
