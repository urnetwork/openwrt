#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
#
# Point package/urnetwork at a published urnetwork/openwrt release:
#
#   scripts/update-feed.sh 2026.12.18-1127500000 [SHA256SUMS]
#
# writes package/urnetwork/version.mk with the version, the sha256 of the
# release's urnetwork-openwrt-<version>-feed-sources.tar (the archive of the
# feed source archives, which the package downloads) and the sha256 of each
# urnetwork-openwrt-<version>-linux-<goarch>.tar.gz in it (the package checks
# the one it takes out), read from the release's SHA256SUMS: the file the
# URnetwork release program signs on every release it publishes, listing the
# release's archives and every file in them (check SHA256SUMS.sig before
# trusting a release by hand). A SHA256SUMS file given is read instead of the
# release's. A release that carries a file per architecture and no
# feed-sources archive (those published before the archives) is refused: the
# package cannot build from it.
set -eu

vc="${1:?usage: $0 <yyyy.m.d>-<code> [SHA256SUMS]}"
case "$vc" in
  [0-9][0-9][0-9][0-9].*-*) ;;
  *) echo "update-feed: $vc is not <yyyy.m.d>-<code>" >&2; exit 2 ;;
esac
here="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"
if [ $# -ge 2 ]; then
  sums="$(cat "$2")"
else
  sums="$(curl -fsSL "https://github.com/urnetwork/openwrt/releases/download/v$vc/SHA256SUMS")"
fi

# sha256_of <file>: its sha256 in SHA256SUMS (exactly one line of 64 lowercase
# hex digits), or the script stops
sha256_of() {
  found="$(printf '%s\n' "$sums" | awk -v f="$1" '$2 == f { print $1 }')"
  case "$found" in
    "") echo "update-feed: SHA256SUMS of $vc has no $1" >&2; exit 1 ;;
    *[!0-9a-f]*) echo "update-feed: SHA256SUMS of $vc has a bad line for $1" >&2; exit 1 ;;
  esac
  [ "${#found}" -eq 64 ] || { echo "update-feed: SHA256SUMS of $vc has a bad line for $1" >&2; exit 1; }
  printf '%s\n' "$found"
}

out="$here/package/urnetwork/version.mk"
sources="$(sha256_of "urnetwork-openwrt-$vc-feed-sources.tar")"
{
  echo "# Written by scripts/update-feed.sh $vc from the urnetwork/openwrt release."
  echo "PKG_VERSION:=${vc%-*}"
  echo "PKG_RELEASE:=${vc##*-}"
  echo
  echo "# sha256 of urnetwork-openwrt-<version>-<code>-feed-sources.tar, the archive"
  echo "# the release carries the feed source archives in"
  echo "URNETWORK_SOURCES_HASH:=$sources"
  echo
  echo "# sha256 of urnetwork-openwrt-<version>-<code>-linux-<goarch>.tar.gz"
  for goarch in $OPENWRT_GOARCHES; do
    hash="$(sha256_of "urnetwork-openwrt-$vc-linux-$goarch.tar.gz")"
    echo "URNETWORK_HASH_$goarch:=$hash"
  done
} > "$out.tmp"
mv "$out.tmp" "$out"
echo "package/urnetwork/version.mk now builds $vc"
