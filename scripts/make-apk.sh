#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# Package one built urnetwork binary for OpenWrt 25.12 and later, whose package
# manager is apk (APK v3 packages), without the OpenWrt SDK:
#
#   VERSION=<yyyy.m.d>-<code> GOARCH=<arch> BIN=<urnetwork binary> OUT_DIR=<dir> scripts/make-apk.sh
#
# writes urnetwork_<version>_<openwrt arch>.apk, one per OpenWrt package
# architecture of that CPU family (apk installs a package only on an
# architecture /etc/apk/arch lists; scripts/openwrt-arches.sh has them, and
# OPENWRT_ARCHES overrides them). Each holds what the feed package installs
# when an OpenWrt 25.12 SDK builds it, laid out as the SDK's
# include/package-pack.mk lays it out:
#   - the files of Package/urnetwork/install, the same as in the .ipk;
#   - /lib/apk/packages/urnetwork.list, .conffiles and .conffiles_static, which
#     default_postinst, default_prerm and sysupgrade read;
#   - post-install and post-upgrade (default_postinst, then the Makefile's
#     postinst) and pre-deinstall (default_prerm, then the Makefile's prerm).
# The package's apk version is <yyyy.m.d>-r<code>.
#
# apk mkpkg (apk-tools 3) writes them in a pinned Alpine container (needs
# Docker; APK_IMAGE overrides the image), as root so that every file belongs to
# root, without network. Every file gets the time the release code gives
# (SOURCE_DATE_EPOCH), so the same input packs the same bytes. Each package is
# extracted again and compared with the files it was made from. Like the SDK's
# packages they are not signed, so a downloaded one installs with
#   apk add --allow-untrusted ./urnetwork_<version>_<arch>.apk
#
# The ${...} in single quotes below are the package scripts' own.
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
package="$here/package/urnetwork"
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"

# apk-tools 3.0.9 (Alpine 3.23.8), the multi-architecture index
default_image="alpine:3.23.8@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"
image="${APK_IMAGE:-$default_image}"

: "${VERSION:?VERSION=<yyyy.m.d>-<code>}" "${GOARCH:?GOARCH=<go arch>}" "${BIN:?BIN=<binary>}" "${OUT_DIR:?OUT_DIR=<dir>}"
if ! [[ "$VERSION" =~ ^[0-9]{4}\.[0-9]{1,2}\.[0-9]{1,2}-[0-9]+$ ]]; then
  echo "make-apk: VERSION $VERSION is not <yyyy.m.d>-<code>" >&2
  exit 2
fi
[ -f "$BIN" ] || { echo "make-apk: no binary $BIN" >&2; exit 1; }
arches="${OPENWRT_ARCHES:-$(openwrt_arches "$GOARCH" || true)}"
[ -n "$arches" ] || { echo "make-apk: no OpenWrt architectures for GOARCH=$GOARCH" >&2; exit 2; }
command -v docker >/dev/null || { echo "make-apk: apk mkpkg runs in Docker, and there is no docker" >&2; exit 1; }

code="${VERSION##*-}"
apk_version="${VERSION%-*}-r$code"
# the code is ten times the seconds since 2023-05-23T00:00:00Z
epoch=$(( 1684800000 + code / 10 ))
stamp=$(TZ=UTC date -r "$epoch" +%Y%m%d%H%M.%S 2>/dev/null || TZ=UTC date -d "@$epoch" +%Y%m%d%H%M.%S)

work="$(mktemp -d "${TMPDIR:-/tmp}/make-apk.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$OUT_DIR"

# block <name>: a define block of the Makefile, as make expands it ($$ to $)
block() {
  awk -v name="$1" '
    $0 == "define " name { body = 1; next }
    body && $0 == "endef" { exit }
    body { gsub(/\$\$/, "$"); print }
  ' "$package/Makefile"
}

# the description on one line, and the dependencies: libc, which every
# OpenWrt package depends on, then the Makefile's +packages
description="$(block Package/urnetwork/description | sed -e 's/^[[:space:]]*//' | tr '\n' ' ' | sed -e 's/[[:space:]]*$//')"
depends="libc $(awk '$1 ~ /^DEPENDS:=/ { for (i = 1; i <= NF; i++) if ($i ~ /^\+/) printf "%s ", substr($i, 2) }' "$package/Makefile" | sed -e 's/ $//')"
[ -n "$description" ] && [ "$depends" != "libc " ] || { echo "make-apk: no description or dependencies in the Makefile" >&2; exit 1; }

# the package's files, as Package/urnetwork/install lays them out
root="$work/root"
install -d -m 0755 "$root/usr/bin" "$root/etc/init.d" "$root/etc/config" "$root/etc/uci-defaults" "$root/lib/upgrade/keep.d" "$root/lib/apk/packages"
install -m 0755 "$BIN" "$root/usr/bin/urnetwork"
install -m 0755 "$package/files/urnetwork.init" "$root/etc/init.d/urnetwork"
install -m 0600 "$package/files/urnetwork.config" "$root/etc/config/urnetwork"
install -m 0755 "$package/files/urnetwork.uci-defaults" "$root/etc/uci-defaults/90-urnetwork"
install -m 0644 "$package/files/urnetwork.keep" "$root/lib/upgrade/keep.d/urnetwork"
# the apk metadata files: the file list (made before the others exist, as
# the SDK makes it), the conffiles and their sha256 when packed
(cd "$root" && find . \( -type f -o -type l \) | sed -e 's|^\.||' | LC_ALL=C sort) > "$work/list"
install -m 0644 "$work/list" "$root/lib/apk/packages/urnetwork.list"
block Package/urnetwork/conffiles | sed -e '/^[[:space:]]*$/d' > "$work/conffiles"
[ -s "$work/conffiles" ] || { echo "make-apk: no conffiles in the Makefile" >&2; exit 1; }
install -m 0644 "$work/conffiles" "$root/lib/apk/packages/urnetwork.conffiles"
while read -r conffile; do
  [ -f "$root$conffile" ] || continue
  sum="$(shasum -a 256 "$root$conffile" 2>/dev/null || sha256sum "$root$conffile")"
  echo "$conffile ${sum%% *}"
done < "$work/conffiles" > "$work/conffiles_static"
install -m 0644 "$work/conffiles_static" "$root/lib/apk/packages/urnetwork.conffiles_static"
find "$root" -exec env TZ=UTC touch -h -t "$stamp" {} +

# the scripts, as include/package-pack.mk writes them for apk
scripts="$work/scripts"
mkdir -p "$scripts"
{
  echo '#!/bin/sh'
  echo '[ "${IPKG_NO_SCRIPT}" = "1" ] && exit 0'
  echo '[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0'
  echo '. ${IPKG_INSTROOT}/lib/functions.sh'
  echo 'export root="${IPKG_INSTROOT}"'
  echo 'export pkgname="urnetwork"'
  echo 'add_group_and_user'
  echo 'default_postinst'
  block Package/urnetwork/postinst | sed -e '/^[[:space:]]*#!/d'
} > "$scripts/post-install"
{
  echo '#!/bin/sh'
  echo 'export PKG_UPGRADE=1'
  sed -e '/^[[:space:]]*#!/d' "$scripts/post-install"
} > "$scripts/post-upgrade"
{
  echo '#!/bin/sh'
  echo '[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0'
  echo '. ${IPKG_INSTROOT}/lib/functions.sh'
  echo 'export root="${IPKG_INSTROOT}"'
  echo 'export pkgname="urnetwork"'
  echo 'default_prerm'
  block Package/urnetwork/prerm | sed -e '/^[[:space:]]*#!/d'
} > "$scripts/pre-deinstall"
for kind in postinst prerm; do
  [ -n "$(block "Package/urnetwork/$kind" | sed -e '/^[[:space:]]*#!/d' -e '/^[[:space:]]*$/d')" ] ||
    { echo "make-apk: no $kind in the Makefile" >&2; exit 1; }
done

# in the container: pack, extract again and compare, then hand the packages
# out as a tar stream, so the container writes nothing on the host
cat > "$work/pack.sh" <<'EOF'
set -eu
cp -a /work/root /tmp/root
chown -R 0:0 /tmp/root
mkdir /tmp/out
for arch in $ARCHES; do
  out="/tmp/out/urnetwork_${FILE_VERSION}_$arch.apk"
  apk mkpkg \
    --info "name:urnetwork" \
    --info "version:$APK_VERSION" \
    --info "description:$DESCRIPTION" \
    --info "arch:$arch" \
    --info "license:MPL-2.0" \
    --info "origin:urnetwork" \
    --info "url:https://ur.io" \
    --info "maintainer:URnetwork <support@ur.io>" \
    --info "depends:$DEPENDS" \
    --script "post-install:/work/scripts/post-install" \
    --script "post-upgrade:/work/scripts/post-upgrade" \
    --script "pre-deinstall:/work/scripts/pre-deinstall" \
    --files /tmp/root \
    --output "$out" >&2
  rm -rf /tmp/extract
  mkdir /tmp/extract
  apk extract --allow-untrusted --destination /tmp/extract "$out" >/dev/null
  for tree in root extract; do
    (cd /tmp/$tree && { find . -type d -exec stat -c '%n %a %u %g' {} +; find . ! -type d -exec stat -c '%n %a %u %g %s' {} +; } | sort) > /tmp/$tree.list
  done
  if ! diff -r /tmp/root /tmp/extract >&2 || ! diff /tmp/root.list /tmp/extract.list >&2; then
    echo "make-apk: $out does not extract to the files it was made from" >&2
    exit 1
  fi
done
cd /tmp/out
tar -cf - urnetwork_*.apk
EOF

docker run --rm --network none \
  -v "$work:/work:ro" \
  -e ARCHES="$arches" -e FILE_VERSION="$VERSION" -e APK_VERSION="$apk_version" \
  -e DESCRIPTION="$description" -e DEPENDS="$depends" -e SOURCE_DATE_EPOCH="$epoch" \
  "$image" /bin/sh /work/pack.sh | tar -xf - -C "$OUT_DIR"

for arch in $arches; do
  [ -s "$OUT_DIR/urnetwork_${VERSION}_$arch.apk" ] || { echo "make-apk: no urnetwork_${VERSION}_$arch.apk" >&2; exit 1; }
  echo "urnetwork_${VERSION}_$arch.apk"
done
