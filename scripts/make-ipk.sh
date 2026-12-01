#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# Package one built urnetwork binary for OpenWrt without the OpenWrt SDK:
#
#   VERSION=<yyyy.m.d>-<code> GOARCH=<arch> BIN=<urnetwork binary> OUT_DIR=<dir> scripts/make-ipk.sh
#
# writes
#   urnetwork-openwrt-<version>-linux-<goarch>.tar.gz   the binary, LICENSE and
#       NOTICE, which package/urnetwork/Makefile downloads by the sha256 in
#       version.mk
#   urnetwork_<version>_<openwrt arch>.ipk              one per OpenWrt package
#       architecture of that CPU family (opkg checks the architecture), with
#       the same files and maintainer scripts the feed package installs
#
# OPENWRT_ARCHES overrides the package architectures. Every file gets a time
# derived from the release code, so the same input packs the same bytes.
# OpenWrt 25 (apk) builds from the feed Makefile instead.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
package="$here/package/urnetwork"

: "${VERSION:?VERSION=<yyyy.m.d>-<code>}" "${GOARCH:?GOARCH=<go arch>}" "${BIN:?BIN=<binary>}" "${OUT_DIR:?OUT_DIR=<dir>}"
if ! [[ "$VERSION" =~ ^[0-9]{4}\.[0-9]{1,2}\.[0-9]{1,2}-[0-9]+$ ]]; then
  echo "make-ipk: VERSION $VERSION is not <yyyy.m.d>-<code>" >&2
  exit 2
fi
[ -f "$BIN" ] || { echo "make-ipk: no binary $BIN" >&2; exit 1; }

default_arches() {
  case "$1" in
    arm64) echo "aarch64_cortex-a53 aarch64_cortex-a72 aarch64_generic" ;;
    arm) echo "arm_cortex-a7 arm_cortex-a7_neon-vfpv4 arm_cortex-a9 arm_cortex-a9_vfpv3-d16 arm_cortex-a15_neon-vfpv4" ;;
    amd64) echo "x86_64" ;;
    386) echo "i386_pentium4" ;;
    mipsle) echo "mipsel_24kc mipsel_74kc" ;;
    mips) echo "mips_24kc" ;;
    mips64le) echo "mips64el_mips64r2" ;;
    mips64) echo "mips64_octeonplus" ;;
    *) return 1 ;;
  esac
}
arches="${OPENWRT_ARCHES:-$(default_arches "$GOARCH" || true)}"
[ -n "$arches" ] || { echo "make-ipk: no OpenWrt architectures for GOARCH=$GOARCH" >&2; exit 2; }

code="${VERSION##*-}"
# the code is ten times the seconds since 2023-05-23T00:00:00Z
epoch=$(( 1684800000 + code / 10 ))
stamp=$(TZ=UTC date -r "$epoch" +%Y%m%d%H%M.%S 2>/dev/null || TZ=UTC date -d "@$epoch" +%Y%m%d%H%M.%S)

work="$(mktemp -d "${TMPDIR:-/tmp}/make-ipk.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$OUT_DIR"

# pack <dir> <out.tar.gz> <entries...>: deterministic, owned by root
pack() {
  local dir="$1" out="$2"
  shift 2
  if tar --version 2>/dev/null | grep -q bsdtar; then
    (cd "$dir" && COPYFILE_DISABLE=1 tar --uid 0 --gid 0 --uname root --gname root --no-xattrs --no-acls --no-fflags \
      -cf - "$@" | gzip -n -9 > "$out")
  else
    (cd "$dir" && tar --owner=0 --group=0 --numeric-owner --mtime="@$epoch" --no-recursion -cf - "$@" | gzip -n -9 > "$out")
  fi
}

# script <name>: a maintainer script's body from the Makefile's define block
script() {
  awk -v name="$1" '
    $0 == "define Package/urnetwork/" name { body = 1; next }
    body && $0 == "endef" { exit }
    body { gsub(/\$\$\{/, "${"); print }
  ' "$package/Makefile"
}

# the release tarball the feed Makefile downloads
mkdir -p "$work/tarball"
cp "$BIN" "$work/tarball/urnetwork"
cp "$here/LICENSE" "$work/tarball/LICENSE"
cp "$here/NOTICE" "$work/tarball/NOTICE"
chmod 0755 "$work/tarball/urnetwork"
chmod 0644 "$work/tarball/LICENSE" "$work/tarball/NOTICE"
TZ=UTC touch -t "$stamp" "$work/tarball/urnetwork" "$work/tarball/LICENSE" "$work/tarball/NOTICE"
pack "$work/tarball" "$OUT_DIR/urnetwork-openwrt-$VERSION-linux-$GOARCH.tar.gz" urnetwork LICENSE NOTICE

# the package's files, as Package/urnetwork/install lays them out
root="$work/root"
install -d -m 0755 "$root/usr/bin" "$root/etc/init.d" "$root/etc/config" "$root/etc/uci-defaults" "$root/lib/upgrade/keep.d"
install -m 0755 "$BIN" "$root/usr/bin/urnetwork"
install -m 0755 "$package/files/urnetwork.init" "$root/etc/init.d/urnetwork"
install -m 0600 "$package/files/urnetwork.config" "$root/etc/config/urnetwork"
install -m 0755 "$package/files/urnetwork.uci-defaults" "$root/etc/uci-defaults/90-urnetwork"
install -m 0644 "$package/files/urnetwork.keep" "$root/lib/upgrade/keep.d/urnetwork"
find "$root" -exec env TZ=UTC touch -h -t "$stamp" {} +
data_entries="./usr ./usr/bin ./usr/bin/urnetwork ./etc ./etc/config ./etc/config/urnetwork ./etc/init.d ./etc/init.d/urnetwork ./etc/uci-defaults ./etc/uci-defaults/90-urnetwork ./lib ./lib/upgrade ./lib/upgrade/keep.d ./lib/upgrade/keep.d/urnetwork"
# shellcheck disable=SC2086
pack "$root" "$work/data.tar.gz" $data_entries
installed=$(( $(wc -c < "$root/usr/bin/urnetwork") + $(wc -c < "$root/etc/init.d/urnetwork") + $(wc -c < "$root/etc/config/urnetwork") + $(wc -c < "$root/etc/uci-defaults/90-urnetwork") + $(wc -c < "$root/lib/upgrade/keep.d/urnetwork") ))

for arch in $arches; do
  ctl="$work/control-$arch"
  mkdir -p "$ctl"
  {
    echo "Package: urnetwork"
    echo "Version: $VERSION"
    echo "Depends: libc, kmod-tun, ip-full, ca-bundle, firewall4"
    echo "Source: https://github.com/urnetwork/openwrt"
    echo "SourceName: urnetwork"
    echo "License: MPL-2.0"
    echo "LicenseFiles: LICENSE NOTICE"
    echo "Section: net"
    echo "SourceDateEpoch: $epoch"
    echo "URL: https://ur.io"
    echo "Maintainer: URnetwork <support@ur.io>"
    echo "Architecture: $arch"
    echo "Installed-Size: $installed"
    echo "Description:  Routes all LAN clients, or the ones you choose, through URnetwork, a"
    echo " decentralized VPN, and can share the router's connection with the network"
    echo " (provider mode). The router's own traffic stays outside the tunnel."
  } > "$ctl/control"
  printf '/etc/config/urnetwork\n' > "$ctl/conffiles"
  for kind in postinst prerm; do
    printf '#!/bin/sh\n[ "${IPKG_NO_SCRIPT}" = "1" ] && exit 0\n[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0\n. ${IPKG_INSTROOT}/lib/functions.sh\ndefault_%s $0 $@\n' "$kind" > "$ctl/$kind"
    script "$kind" > "$ctl/$kind-pkg"
    [ -s "$ctl/$kind-pkg" ] || { echo "make-ipk: no $kind in the Makefile" >&2; exit 1; }
    chmod 0755 "$ctl/$kind" "$ctl/$kind-pkg"
  done
  chmod 0644 "$ctl/control" "$ctl/conffiles"
  TZ=UTC touch -t "$stamp" "$ctl"/*
  pack "$ctl" "$work/control.tar.gz" ./control ./conffiles ./postinst ./postinst-pkg ./prerm ./prerm-pkg

  outer="$work/outer-$arch"
  mkdir -p "$outer"
  printf '2.0\n' > "$outer/debian-binary"
  cp "$work/data.tar.gz" "$work/control.tar.gz" "$outer/"
  TZ=UTC touch -t "$stamp" "$outer"/*
  pack "$outer" "$OUT_DIR/urnetwork_${VERSION}_$arch.ipk" ./debian-binary ./data.tar.gz ./control.tar.gz
done

ls -1 "$OUT_DIR" | grep -E "^urnetwork(-openwrt-${VERSION}-linux-${GOARCH}\.tar\.gz|_${VERSION}_.*\.ipk)$"
