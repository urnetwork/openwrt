#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# The packages on real OpenWrt userland, in arm64 (armsr-armv8) rootfs
# containers: OpenWrt 24.10 installs the .ipk with opkg, OpenWrt 25.12 and the
# current snapshot install the .apk with apk. In each, the package manager
# installs the package and its dependencies (from downloads.openwrt.org), which
# runs the uci-defaults zone and enables the service; the daemon (signed out,
# so it contacts nothing) answers on its control socket, through the init
# script's status too, and keeps its own log; the LAN routing is
# applied and cleared with the router's own ip and nft
# (router/integration_linux_test.go); a newer package upgrades it and keeps a
# changed /etc/config/urnetwork; and removing the package removes the zone and
# the binary. Needs Docker and network.
#
#   tests/openwrt-rootfs.sh                    # 24.10.8, 25.12.6 and SNAPSHOT
#   tests/openwrt-rootfs.sh 25.12.6 SNAPSHOT   # some of them
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
releases=("$@")
[ "${#releases[@]}" -gt 0 ] || releases=(24.10.8 25.12.6 SNAPSHOT)
# OpenWrt labels the images with its own architecture name
platform="linux/aarch64_generic"
v1="2026.11.28-1111111110"
v2="2026.11.29-1111999990"
work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-test.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT

cd "$here"
for v in "$v1" "$v2"; do
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-w -s -X main.Version=$v" -o "$work/urnetwork-$v" ./cmd/urnetwork
  VERSION="$v" GOARCH=arm64 BIN="$work/urnetwork-$v" OUT_DIR="$work/out" OPENWRT_ARCHES=aarch64_generic scripts/make-ipk.sh >/dev/null
  VERSION="$v" GOARCH=arm64 BIN="$work/urnetwork-$v" OUT_DIR="$work/out" OPENWRT_ARCHES=aarch64_generic scripts/make-apk.sh >/dev/null
done
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o "$work/router.test" ./router/

for release in "${releases[@]}"; do
  echo "=== OpenWrt $release"
  docker run --rm --pull always --platform "$platform" --cap-add NET_ADMIN --device /dev/net/tun \
    -e V1="$v1" -e V2="$v2" -v "$work:/work:ro" "openwrt/rootfs:armsr-armv8-$release" /bin/sh -c '
set -e
mkdir -p /var/lock /var/run
if command -v apk >/dev/null 2>&1; then
  format=apk
  apk update >/dev/null 2>&1 || { echo "apk update failed"; exit 1; }
  install() { apk add --allow-untrusted "$1"; }
  remove() { apk del urnetwork; }
  installed() { apk list --installed urnetwork | grep -q "^urnetwork-$1 "; }
  v1=${V1%-*}-r${V1##*-}
  v2=${V2%-*}-r${V2##*-}
else
  format=ipk
  mkdir -p /tmp/opkg-lists
  opkg update >/dev/null 2>&1 || { echo "opkg update failed"; exit 1; }
  install() { opkg install "$1"; }
  remove() { opkg remove urnetwork; }
  installed() { opkg list-installed | grep -q "^urnetwork - $1\$"; }
  v1=$V1
  v2=$V2
fi
echo "== install ($format)"
install /work/out/urnetwork_${V1}_aarch64_generic.$format
installed "$v1" && echo "urnetwork $v1 installed"
[ -x /usr/bin/urnetwork ] && [ -x /etc/init.d/urnetwork ] && [ -f /etc/config/urnetwork ]
ls /etc/rc.d/ | grep -q urnetwork && echo "service enabled"
echo "== firewall zone"
[ "$(uci -q get firewall.urnetwork.device)" = "urnet0" ]
[ "$(uci -q get firewall.urnetwork.masq)" = "1" ] && [ "$(uci -q get firewall.urnetwork.input)" = "REJECT" ]
[ "$(uci -q get firewall.urnetwork_lan.src)" = "lan" ] && [ "$(uci -q get firewall.urnetwork_lan.dest)" = "urnetwork" ]
fw4 check && echo "fw4 accepts the zone"
echo "== daemon, signed out"
[ "$(/usr/bin/urnetwork version)" = "$V1" ]
/usr/bin/urnetwork daemon >/tmp/urnetworkd.log 2>&1 &
pid=$!
for i in 1 2 3 4 5 6 7 8 9 10; do /usr/bin/urnetwork status --json >/tmp/status.json 2>/dev/null && break; sleep 1; done
cat /tmp/status.json
grep -q "\"signed_in\": false" /tmp/status.json
/usr/bin/urnetwork status
/etc/init.d/urnetwork status | grep -q "Signed in    no" || { echo "/etc/init.d/urnetwork status is not the daemon status"; exit 1; }
echo "/etc/init.d/urnetwork status shows the daemon status"
/usr/bin/urnetwork log | grep -q "urnetworkd: signed out" || { echo "no daemon log"; /usr/bin/urnetwork log; exit 1; }
echo "the daemon keeps its own log"
kill $pid; wait $pid 2>/dev/null || true
echo "== routing with ip and nft"
URNETWORK_OPENWRT_INTEGRATION=1 /work/router.test -test.run TestOpenWrtAppliesAndClearsTheRouting -test.v
echo "== upgrade, keeping a changed configuration"
uci set urnetwork.main.location=de
uci commit urnetwork
install /work/out/urnetwork_${V2}_aarch64_generic.$format
installed "$v2" && echo "urnetwork $v2 installed"
[ "$(/usr/bin/urnetwork version)" = "$V2" ]
[ "$(uci -q get urnetwork.main.location)" = "de" ] && echo "configuration kept"
[ "$(uci -q get firewall.urnetwork.device)" = "urnet0" ] && ls /etc/rc.d/ | grep -q urnetwork
echo "== remove"
remove
if uci -q get firewall.urnetwork >/dev/null || uci -q get firewall.urnetwork_lan >/dev/null; then echo "the zone survived removal"; exit 1; fi
[ ! -e /usr/bin/urnetwork ] && [ ! -e /etc/init.d/urnetwork ]
if ls /etc/rc.d/ | grep -q urnetwork; then echo "the service is still enabled"; exit 1; fi
echo "OPENWRT ROOTFS TEST PASSED ($format)"
'
done
