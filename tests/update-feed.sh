#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
#
# scripts/update-feed.sh against synthetic SHA256SUMS files, without network:
# a release of archives (the release's feed-sources archive and every feed
# source archive in it) writes version.mk with both kinds of hash; a release
# without the feed-sources archive (a file per architecture) and a list with a
# bad line are refused and leave version.mk as it was. test.sh runs it.
set -eu

here="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-update-feed.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/scripts" "$work/package/urnetwork"
cp "$here/scripts/update-feed.sh" "$here/scripts/openwrt-arches.sh" "$work/scripts/"
cp "$here/package/urnetwork/version.mk" "$work/package/urnetwork/"
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"

vc=2026.1.1-1000000000
fail() { echo "update-feed test: $*" >&2; exit 1; }
hex() { printf '%064d' "$1"; }

# a release of archives: the archives and every file in them
{
  echo "$(hex 1)  urnetwork-openwrt-$vc-apk.tar"
  echo "$(hex 2)  urnetwork-openwrt-$vc-feed-sources.tar"
  echo "$(hex 3)  urnetwork-openwrt-$vc-ipk.tar"
  n=10
  for goarch in $OPENWRT_GOARCHES; do
    echo "$(hex $n)  urnetwork-openwrt-$vc-linux-$goarch.tar.gz"
    n=$((n + 1))
  done
  echo "$(hex 99)  urnetwork_${vc}_x86_64.ipk"
} > "$work/archives.sums"
"$work/scripts/update-feed.sh" "$vc" "$work/archives.sums" >/dev/null
mk="$work/package/urnetwork/version.mk"
grep -qx "PKG_VERSION:=2026.1.1" "$mk" || fail "no PKG_VERSION"
grep -qx "PKG_RELEASE:=1000000000" "$mk" || fail "no PKG_RELEASE"
grep -qx "URNETWORK_SOURCES_HASH:=$(hex 2)" "$mk" || fail "no URNETWORK_SOURCES_HASH of the feed-sources archive"
n=10
for goarch in $OPENWRT_GOARCHES; do
  grep -qx "URNETWORK_HASH_$goarch:=$(hex $n)" "$mk" || fail "no URNETWORK_HASH_$goarch"
  n=$((n + 1))
done
cp "$mk" "$work/good.mk"

# a release with a file per architecture and no feed-sources archive, and a
# list with a bad line: refused, version.mk unchanged
grep -v -- "-feed-sources.tar" "$work/archives.sums" > "$work/per-file.sums"
sed "s/^$(hex 10)/$(hex 10)x/" "$work/archives.sums" > "$work/bad.sums"
for sums in per-file bad; do
  if "$work/scripts/update-feed.sh" "$vc" "$work/$sums.sums" >/dev/null 2>&1; then
    fail "the $sums list was accepted"
  fi
  cmp -s "$mk" "$work/good.mk" || fail "the $sums list changed version.mk"
done
echo "update-feed: tests passed"
