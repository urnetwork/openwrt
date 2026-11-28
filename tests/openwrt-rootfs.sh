#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# The package on real OpenWrt userland: an OpenWrt 24.10 rootfs container
# (armsr-armv8, arm64) installs the .ipk with opkg, which runs the
# uci-defaults zone and enables the service; the daemon (signed out, so it
# contacts nothing) answers on its control socket; the LAN routing is applied
# and cleared with the router's own ip and nft (router/integration_linux_test.go);
# and removing the package removes the zone. Needs Docker; the container
# fetches the dependencies from downloads.openwrt.org.
#
#   tests/openwrt-rootfs.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
image="${OPENWRT_IMAGE:-openwrt/rootfs:armsr-armv8-24.10.4}"
# OpenWrt labels the image with its own architecture name
platform="${OPENWRT_PLATFORM:-linux/aarch64_generic}"
version="2026.11.28-1111111110"
work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-test.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT

cd "$here"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-w -s -X main.Version=$version" -o "$work/urnetwork" ./cmd/urnetwork
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o "$work/router.test" ./router/
VERSION="$version" GOARCH=arm64 BIN="$work/urnetwork" OUT_DIR="$work/out" OPENWRT_ARCHES=aarch64_generic scripts/make-ipk.sh

docker run --rm --platform "$platform" --cap-add NET_ADMIN --device /dev/net/tun -v "$work:/work:ro" "$image" /bin/sh -c '
set -e
mkdir -p /var/lock /var/run /tmp/opkg-lists
opkg update >/dev/null 2>&1 || { echo "opkg update failed"; exit 1; }
echo "== install"
opkg install /work/out/urnetwork_*_aarch64_generic.ipk
opkg list-installed | grep -q "^urnetwork - 2026.11.28-1111111110$"
[ -x /usr/bin/urnetwork ] && [ -x /etc/init.d/urnetwork ] && [ -f /etc/config/urnetwork ]
ls /etc/rc.d/ | grep -q urnetwork && echo "service enabled"
echo "== firewall zone"
[ "$(uci -q get firewall.urnetwork.device)" = "urnet0" ]
[ "$(uci -q get firewall.urnetwork.masq)" = "1" ] && [ "$(uci -q get firewall.urnetwork.input)" = "REJECT" ]
[ "$(uci -q get firewall.urnetwork_lan.src)" = "lan" ] && [ "$(uci -q get firewall.urnetwork_lan.dest)" = "urnetwork" ]
fw4 check && echo "fw4 accepts the zone"
echo "== daemon, signed out"
/usr/bin/urnetwork version
/usr/bin/urnetwork daemon >/tmp/urnetworkd.log 2>&1 &
pid=$!
for i in 1 2 3 4 5 6 7 8 9 10; do /usr/bin/urnetwork status --json >/tmp/status.json 2>/dev/null && break; sleep 1; done
cat /tmp/status.json
grep -q "\"signed_in\": false" /tmp/status.json
/usr/bin/urnetwork status
kill $pid; wait $pid 2>/dev/null || true
echo "== routing with ip and nft"
URNETWORK_OPENWRT_INTEGRATION=1 /work/router.test -test.run TestOpenWrtAppliesAndClearsTheRouting -test.v
echo "== remove"
opkg remove urnetwork
if uci -q get firewall.urnetwork >/dev/null || uci -q get firewall.urnetwork_lan >/dev/null; then echo "the zone survived removal"; exit 1; fi
[ ! -e /usr/bin/urnetwork ]
echo "OPENWRT ROOTFS TEST PASSED"
'
