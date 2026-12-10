#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# A URnetwork package feed for the installer's tests, laid out and signed as
# the release program publishes the real one (factury release, channel
# openwrt; router/feed.go names the layout), but signed with test keys:
#
#   tests/make-test-feed.sh <out dir> <keys dir> <package>...
#
# For each package architecture of the given .ipk and .apk files, <out dir>
# gets
#   opkg/<arch>/Packages, Packages.gz, Packages.sig and the .ipk files: the
#       index as OpenWrt's ipkg-make-index.sh writes it (each package's control
#       with Filename, Size and SHA256sum before Description), signed with
#       usign over Packages, as OpenWrt's feeds are
#   apk/<arch>/packages.adb and urnetwork-<apk version>.apk: the apk v3 index
#       (apk mkndx, signed with the apk key), the packages named as apk fetches
#       them (${name}-${version}.apk)
# <keys dir> holds usign.sec (a usign secret key) and apk.pem (an ECDSA P-256
# private key, PEM); `make-test-feed.sh --keys <keys dir>` makes a new pair
# there, with usign.pub and apk.pub.pem. A directory of an earlier run is
# replaced. Needs Docker; usign runs in an OpenWrt rootfs, apk in the Alpine
# image make-apk.sh packs with, both without network.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
openwrt_image="openwrt/rootfs:armsr-armv8-24.10.8@sha256:dbe092b7f10824b858e0f6a4501f572e15c5c8739b2815010fbc2868870ea60a"
apk_image="$(sed -n 's/^default_image="\(.*\)"$/\1/p' "$here/scripts/make-apk.sh")"
[ -n "$apk_image" ] || { echo "make-test-feed: no default_image in make-apk.sh" >&2; exit 1; }

if [ "${1:-}" = "--keys" ]; then
  keys="${2:?--keys <dir>}"
  mkdir -p "$keys"
  keys="$(cd "$keys" && pwd)"
  rm -f "$keys/usign.sec" "$keys/usign.pub" "$keys/apk.pem" "$keys/apk.pub.pem"
  docker run --rm --network none --platform linux/aarch64_generic -v "$keys:/k" "$openwrt_image" \
    usign -G -s /k/usign.sec -p /k/usign.pub -c "urnetwork openwrt feed (test)"
  openssl ecparam -name prime256v1 -genkey -noout -out "$keys/apk.pem" 2>/dev/null
  openssl ec -in "$keys/apk.pem" -pubout -out "$keys/apk.pub.pem" 2>/dev/null
  chmod 0600 "$keys/usign.sec" "$keys/apk.pem"
  exit 0
fi

out="${1:?usage: $0 <out dir> <keys dir> <package>...}"
keys="$(cd "${2:?keys dir}" && pwd)"
shift 2
[ "$#" -gt 0 ] || { echo "make-test-feed: no packages" >&2; exit 2; }
[ -f "$keys/usign.sec" ] && [ -f "$keys/apk.pem" ] || { echo "make-test-feed: no usign.sec and apk.pem in $keys" >&2; exit 1; }

rm -rf "$out"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/make-test-feed.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT

# the file name says the architecture: urnetwork_<version>_<arch>.<ipk|apk>
for pkg in "$@"; do
  name="$(basename "$pkg")"
  rest="${name#urnetwork_}"
  version="${rest%%_*}"
  arch="${rest#*_}"
  arch="${arch%.*}"
  case "$name" in
    urnetwork_*_*.ipk)
      mkdir -p "$out/opkg/$arch"
      cp "$pkg" "$out/opkg/$arch/$name"
      ;;
    urnetwork_*_*.apk)
      mkdir -p "$work/apk/$arch"
      cp "$pkg" "$work/apk/$arch/urnetwork-${version%-*}-r${version##*-}.apk"
      ;;
    *) echo "make-test-feed: $name is not urnetwork_<version>_<arch>.ipk or .apk" >&2; exit 2 ;;
  esac
done

if [ -d "$out/opkg" ]; then
  cat > "$work/opkg.sh" <<'EOF'
set -eu
for dir in /out/opkg/*/; do
  cd "$dir"
  : > Packages
  for pkg in $(ls *.ipk | sort); do
    size=$(wc -c < "$pkg" | tr -d ' ')
    sum=$(sha256sum "$pkg" | cut -d' ' -f1)
    tar -xzOf "$pkg" ./control.tar.gz | tar -xzOf - ./control |
      sed -e "s/^Description:/Filename: $pkg\nSize: $size\nSHA256sum: $sum\nDescription:/" >> Packages
    echo >> Packages
  done
  gzip -9n -c Packages > Packages.gz
  usign -S -m Packages -s /keys/usign.sec -x Packages.sig
done
EOF
  docker run --rm --network none --platform linux/aarch64_generic -v "$out:/out" -v "$keys:/keys:ro" -v "$work:/work:ro" \
    "$openwrt_image" /bin/sh /work/opkg.sh
fi

if [ -d "$work/apk" ]; then
  cat > "$work/apk.sh" <<'EOF'
set -eu
for dir in /work/apk/*/; do
  arch=$(basename "$dir")
  mkdir -p "/out/apk/$arch"
  cp "$dir"/*.apk "/out/apk/$arch/"
  cd "/out/apk/$arch"
  apk mkndx --allow-untrusted --sign-key /keys/apk.pem --output packages.adb *.apk >/dev/null
done
EOF
  docker run --rm --network none -v "$out:/out" -v "$keys:/keys:ro" -v "$work:/work:ro" "$apk_image" /bin/sh /work/apk.sh
fi
find "$out" -type f | sed "s|^$out/||" | sort
