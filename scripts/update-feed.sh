#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
#
# Point package/urnetwork at a published urnetwork/openwrt release:
#
#   scripts/update-feed.sh 2026.12.1-1112345670
#
# writes package/urnetwork/version.mk with the version and the sha256 of each
# urnetwork-openwrt-<version>-linux-<goarch>.tar.gz, read from the release's
# SHA256SUMS (the file the URnetwork release program signs on every release
# it publishes; check SHA256SUMS.sig before trusting a release by hand).
set -eu

vc="${1:?usage: $0 <yyyy.m.d>-<code>}"
case "$vc" in
  [0-9][0-9][0-9][0-9].*-*) ;;
  *) echo "update-feed: $vc is not <yyyy.m.d>-<code>" >&2; exit 2 ;;
esac
here="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"
sums="$(curl -fsSL "https://github.com/urnetwork/openwrt/releases/download/v$vc/SHA256SUMS")"

{
  echo "# Written by scripts/update-feed.sh $vc from the urnetwork/openwrt release."
  echo "PKG_VERSION:=${vc%-*}"
  echo "PKG_RELEASE:=${vc##*-}"
  echo
  echo "# sha256 of urnetwork-openwrt-<version>-<code>-linux-<goarch>.tar.gz"
  for goarch in $OPENWRT_GOARCHES; do
    sum="$(printf '%s\n' "$sums" | awk -v f="urnetwork-openwrt-$vc-linux-$goarch.tar.gz" '$2 == f { print $1 }')"
    case "$sum" in
      [0-9a-f]*) [ "${#sum}" -eq 64 ] || { echo "update-feed: bad sha256 for $goarch" >&2; exit 1; } ;;
      "") echo "update-feed: the release has no $goarch tarball" >&2; exit 1 ;;
    esac
    echo "URNETWORK_HASH_$goarch:=$sum"
  done
} > "$here/package/urnetwork/version.mk.tmp"
mv "$here/package/urnetwork/version.mk.tmp" "$here/package/urnetwork/version.mk"
echo "package/urnetwork/version.mk now builds $vc"
