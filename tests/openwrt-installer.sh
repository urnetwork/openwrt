#!/bin/bash
# SPDX-License-Identifier: MPL-2.0
#
# The one-line installer (install.sh) end to end on real OpenWrt userland: in
# arm64 (armsr-armv8) rootfs containers of OpenWrt 24.10 (opkg) and 25.12
# (apk), against a local package feed laid out and signed as the release
# program publishes the real one, but with throwaway keys
# (tests/make-test-feed.sh). A container on the same Docker network serves the
# feed and test copies of the installer over HTTP with OpenWrt's uhttpd; a
# test copy differs from install.sh only in its three pin lines (the feed's
# URL and the two keys). The packages are this checkout's, built with -tags
# openwrt_e2e, whose sign-in takes the auth code e2e-good-code without the
# platform (router/login_e2e.go). The dependencies (kmod-tun, ip-full,
# ca-bundle, firewall4) come from downloads.openwrt.org. For each release:
#
#   1. a fresh install with prompts, on a real terminal (tests/tty-driver.py):
#      a refused auth code is asked again; the mode question shows four
#      choices with none preselected, asks again on an empty or unknown
#      answer, and its answer applies (both);
#   2. a fresh install with flags (--auth-code, --mode provider), no terminal;
#   3. a fresh install with neither flags nor a terminal: not signed in, and
#      the mode is neither, the apps' default, with one line on changing it;
#   4. refusals, each leaving nothing installed and no feed or key behind: an
#      index signed by another key, an index changed after signing (both "does
#      not verify"), a package whose bytes differ from the signed index's, and
#      a feed that is not there ("cannot download", not "does not verify");
#   5. updates through the package manager: a newer version in the feed is
#      installed by `urnetwork update --auto` (the daily job), except while
#      `urnetwork set auto-update off`; the package keeps the feed, its key and
#      one daily job; removing the package takes all three away.
#
#   tests/openwrt-installer.sh                   # 24.10.8 and 25.12.6
#   tests/openwrt-installer.sh 25.12.6 SNAPSHOT  # some of them
#
# Needs Go, Docker, python3, openssl and network.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
releases=("$@")
[ "${#releases[@]}" -gt 0 ] || releases=(24.10.8 25.12.6)
platform="linux/aarch64_generic"
v1="2026.12.1-1100000000"
v2="2026.12.2-1100900000"
id="$$"
net="urnetwork-installer-$id"

image_for() {
  case "$1" in
    24.10.8) echo "openwrt/rootfs:armsr-armv8-24.10.8@sha256:dbe092b7f10824b858e0f6a4501f572e15c5c8739b2815010fbc2868870ea60a" ;;
    25.12.6) echo "openwrt/rootfs:armsr-armv8-25.12.6@sha256:22f13387da208c0fb4150c41f3ec12e34cc5994a0717a49e50aa9f9ae6cb5e7b" ;;
    SNAPSHOT) echo "openwrt/rootfs:armsr-armv8-SNAPSHOT" ;;
    *) echo "openwrt-installer: no image for OpenWrt $1" >&2; return 1 ;;
  esac
}
for release in "${releases[@]}"; do image_for "$release" >/dev/null; done

work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-installer.XXXXXXXX")"
containers=()
cleanup() {
  for c in "${containers[@]+"${containers[@]}"}"; do docker rm -f "$c" >/dev/null 2>&1 || true; done
  docker network rm "$net" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

failures=0
pass() { echo "PASS: $*"; }
fail_check() { echo "FAIL: $*"; failures=$((failures + 1)); }

echo "== test keys"
cd "$here"
tests/make-test-feed.sh --keys "$work/keys"
tests/make-test-feed.sh --keys "$work/other-keys"
usign_key="$(sed -n 2p "$work/keys/usign.pub")"
apk_key="$(sed '1d;$d' "$work/keys/apk.pub.pem" | tr -d '\n')"

echo "== packages $v1 and $v2 (aarch64_generic, -tags openwrt_e2e, pinned to the test feed)"
pins="-X github.com/urnetwork/openwrt/router.feedUrl=http://feed/good/openwrt"
pins="$pins -X github.com/urnetwork/openwrt/router.feedUsignPublicKey=$usign_key"
pins="$pins -X github.com/urnetwork/openwrt/router.feedApkPublicKey=$apk_key"
for v in "$v1" "$v2"; do
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags openwrt_e2e -trimpath -ldflags "-w -s -X main.Version=$v $pins" -o "$work/urnetwork-$v" ./cmd/urnetwork
  VERSION="$v" GOARCH=arm64 BIN="$work/urnetwork-$v" OUT_DIR="$work/pkg" OPENWRT_ARCHES=aarch64_generic scripts/make-ipk.sh >/dev/null
  VERSION="$v" GOARCH=arm64 BIN="$work/urnetwork-$v" OUT_DIR="$work/pkg" OPENWRT_ARCHES=aarch64_generic scripts/make-apk.sh >/dev/null
done
pkgs() { echo "$work/pkg/urnetwork_$1_aarch64_generic.ipk" "$work/pkg/urnetwork_$1_aarch64_generic.apk"; }

echo "== test feeds"
www="$work/www"
mkdir -p "$www/install"
# shellcheck disable=SC2046
tests/make-test-feed.sh "$www/good/openwrt" "$work/keys" $(pkgs "$v1") >/dev/null
# shellcheck disable=SC2046
tests/make-test-feed.sh "$www/bad-key/openwrt" "$work/other-keys" $(pkgs "$v1") >/dev/null
# an index changed after it was signed
cp -R "$www/good" "$www/bad-index"
sed -i.orig 's/^Section: net$/Section: xnet/' "$www/bad-index/openwrt/opkg/aarch64_generic/Packages"
rm -f "$www/bad-index/openwrt/opkg/aarch64_generic/Packages.orig"
gzip -9n -c "$www/bad-index/openwrt/opkg/aarch64_generic/Packages" > "$www/bad-index/openwrt/opkg/aarch64_generic/Packages.gz"
# the apk index is deflated ("ADBd"): inflate it, change one letter of the
# description, and keep its signature
python3 -I - "$www/bad-index/openwrt/apk/aarch64_generic/packages.adb" <<'EOF'
import sys, zlib
p = sys.argv[1]
b = open(p, "rb").read()
if b[:4] == b"ADBd":
    b = zlib.decompress(b[4:], -15)
b = bytearray(b)
i = b.index(b"Routes all LAN clients")
b[i] ^= 0x20
open(p, "wb").write(bytes(b))
EOF
# a package whose bytes are not the ones the signed index names
cp -R "$www/good" "$www/bad-package"
cp "$work/pkg/urnetwork_${v2}_aarch64_generic.ipk" "$www/bad-package/openwrt/opkg/aarch64_generic/urnetwork_${v1}_aarch64_generic.ipk"
cp "$work/pkg/urnetwork_${v2}_aarch64_generic.apk" "$www/bad-package/openwrt/apk/aarch64_generic/urnetwork-${v1%-*}-r${v1##*-}.apk"

# the test copies of the installer: install.sh with its three pins replaced
# (missing: a feed the server does not have)
for feed in good bad-key bad-index bad-package missing; do
  FEED="http://feed/$feed/openwrt" USIGN_KEY="$usign_key" APK_KEY="$apk_key" python3 -I - "$here/install.sh" "$www/install/$feed.sh" <<'EOF'
import os, sys
src, dst = sys.argv[1], sys.argv[2]
text = open(src).read()
pins = {
    "\tfeed_base='https://apt.ur.io/openwrt'\n": "\tfeed_base='%s'\n" % os.environ["FEED"],
    "\tusign_key=''\n": "\tusign_key='%s'\n" % os.environ["USIGN_KEY"],
    "\tapk_key=''\n": "\tapk_key='%s'\n" % os.environ["APK_KEY"],
}
for old, new in pins.items():
    if text.count(old) != 1:
        sys.exit("install.sh does not hold the line %r once" % old)
    text = text.replace(old, new)
open(dst, "w").write(text)
EOF
done

echo "== feed server"
docker network create "$net" >/dev/null
containers+=("urnetwork-feed-$id")
# on IPv6 too: the network has it, and uclient-fetch connects to the AAAA
docker run -d --name "urnetwork-feed-$id" --network "$net" --network-alias feed --platform "$platform" \
  -v "$www:/www:ro" "$(image_for 24.10.8)" /usr/sbin/uhttpd -f -p 0.0.0.0:80 -p '[::]:80' -h /www >/dev/null
# `wget | sh` runs nothing, and exits 0, when the download fails: the server
# must answer before any test counts
ready=
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if [ "$(docker run --rm --network "$net" --platform "$platform" "$(image_for 24.10.8)" \
    /bin/sh -c 'wget -qO- http://feed/install/good.sh | head -n 1')" = "#!/bin/sh" ]; then
    ready=1
    break
  fi
  sleep 1
done
[ -n "$ready" ] || { echo "openwrt-installer: the feed server does not answer"; exit 1; }

# start <release> <name>: a fresh router, kept running for docker exec; its
# name is in $started
start() {
  started="urnetwork-test-$id-$2"
  containers+=("$started")
  docker run -d --name "$started" --network "$net" --platform "$platform" --cap-add NET_ADMIN --device /dev/net/tun \
    "$(image_for "$1")" /bin/sh -c 'mkdir -p /var/lock /var/run /tmp/.uci; exec sleep 7200' >/dev/null
}

# state <container>: what the router has, one key=value per line
state() {
  docker exec "$1" /bin/sh -c '
if command -v apk >/dev/null 2>&1; then
  echo "pm=apk"
  echo "installed=$(apk list --installed urnetwork 2>/dev/null | sed -n "s/^urnetwork-\([^ ]*\) .*/\1/p")"
  echo "feed=$(cat /etc/apk/repositories.d/urnetwork.list 2>/dev/null)"
  [ -s /etc/apk/keys/urnetwork.pem ] && echo "key=yes" || echo "key=no"
else
  echo "pm=opkg"
  echo "installed=$(opkg list-installed urnetwork 2>/dev/null | sed -n "s/^urnetwork - //p")"
  echo "feed=$(cat /etc/opkg/urnetwork.conf 2>/dev/null)"
  [ -n "$(grep -l "^untrusted comment: urnetwork openwrt feed" /etc/opkg/keys/* 2>/dev/null)" ] && echo "key=yes" || echo "key=no"
fi
echo "version=$(/usr/bin/urnetwork version 2>/dev/null)"
echo "jwt=$(cat /etc/urnetwork/jwt 2>/dev/null)"
echo "vpn=$(uci -q get urnetwork.main.vpn)"
echo "provide=$(uci -q get urnetwork.main.provide_mode)"
cron=$(grep -c "/usr/bin/urnetwork update --auto" /etc/crontabs/root 2>/dev/null)
echo "cron=${cron:-0}"
'
}

# expect_state <label> <state> <key=value>...
expect_state() {
  local label="$1" got="$2" kv
  shift 2
  for kv in "$@"; do
    # a here-string, not a pipe: grep -q stops reading at a match, and a
    # printf still writing then fails the pipeline under pipefail
    if grep -qxF -- "$kv" <<<"$got"; then
      pass "$label: $kv"
    else
      fail_check "$label: want $kv, have $(grep "^${kv%%=*}=" <<<"$got" || echo "nothing")"
    fi
  done
}

# expect_output <label> <file> <fixed string>...
expect_output() {
  local label="$1" file="$2" s
  shift 2
  for s in "$@"; do
    if grep -qF -- "$s" "$file"; then pass "$label: says \"$s\""; else fail_check "$label: does not say \"$s\""; fi
  done
}

pkg_version() {
  # the package manager's form of a version: apk writes <yyyy.m.d>-r<code>
  if [ "$1" = apk ]; then echo "${2%-*}-r${2##*-}"; else echo "$2"; fi
}

for release in "${releases[@]}"; do
  echo "=== OpenWrt $release"
  case "$release" in 24.*) pm=opkg; feed_line="src/gz urnetwork http://feed/good/openwrt/opkg/aarch64_generic" ;;
    *) pm=apk; feed_line="http://feed/good/openwrt/apk/aarch64_generic/packages.adb" ;; esac
  tag="$(echo "$release" | tr '.' '-')"
  # the feed holds v1 while the installs run
  # shellcheck disable=SC2046
  tests/make-test-feed.sh "$www/good/openwrt" "$work/keys" $(pkgs "$v1") >/dev/null

  echo "== 1. prompts on a terminal"
  start "$release" "$tag-prompts"
  a="$started"
  cat > "$work/answers" <<'EOF'
expect Auth code \(from the URnetwork app
send e2e-wrong-code
expect invalid auth code
expect Auth code \(from the URnetwork app
send e2e-good-code
expect Signed in\.
expect Choose 1, 2, 3 or 4:
send
expect Choose 1, 2, 3 or 4:
send 7
expect Choose 1, 2, 3 or 4:
send 3
expect Mode: both\.
EOF
  set +e
  python3 -I tests/tty-driver.py "$work/answers" -- docker exec -it "$a" /bin/sh -c 'wget -qO- http://feed/install/good.sh | sh' > "$work/prompts.log" 2>&1
  status=$?
  set -e
  tr -d '\r' < "$work/prompts.log" > "$work/prompts.txt"
  if [ "$status" = 0 ]; then pass "prompts: the installer exits 0"; else fail_check "prompts: exit $status"; cat "$work/prompts.txt"; fi
  expect_output prompts "$work/prompts.txt" \
    "What should this router do with URnetwork?" \
    "  1) LAN VPN: route the devices on this router's LAN through URnetwork" \
    "  2) Provider: share this router's internet connection with URnetwork" \
    "  3) Both: LAN VPN and provider" \
    "  4) Neither: no LAN VPN and no providing"
  if [ "$(grep -o 'Choose 1, 2, 3 or 4:' "$work/prompts.txt" | wc -l | tr -d ' ')" = 3 ]; then
    pass "prompts: an empty and an unknown answer are asked again"
  else
    fail_check "prompts: the mode question was not asked three times"
  fi
  if grep -qiE 'default|\[[1-4]\]|\([1-4]\)' "$work/prompts.txt"; then
    fail_check "prompts: an answer looks preselected"
  else
    pass "prompts: no answer is preselected"
  fi
  expect_state prompts "$(state "$a")" "installed=$(pkg_version $pm "$v1")" "version=$v1" "jwt=e2e-jwt" "vpn=1" "provide=always" \
    "feed=$feed_line" "key=yes" "cron=1"

  echo "== 2. flags, no terminal"
  start "$release" "$tag-flags"
  b="$started"
  if docker exec "$b" /bin/sh -c 'wget -qO- http://feed/install/good.sh | sh -s -- --auth-code e2e-good-code --mode provider' > "$work/flags.txt" 2>&1; then
    pass "flags: the installer exits 0"
  else
    fail_check "flags: the installer failed"; cat "$work/flags.txt"
  fi
  expect_output flags "$work/flags.txt" "Signed in." "Mode: provider."
  expect_state flags "$(state "$b")" "installed=$(pkg_version $pm "$v1")" "jwt=e2e-jwt" "vpn=0" "provide=always" "feed=$feed_line" "key=yes" "cron=1"

  echo "== 3. neither flags nor a terminal"
  start "$release" "$tag-plain"
  c="$started"
  if docker exec "$c" /bin/sh -c 'wget -qO- http://feed/install/good.sh | sh' > "$work/plain.txt" 2>&1; then
    pass "plain: the installer exits 0"
  else
    fail_check "plain: the installer failed"; cat "$work/plain.txt"
  fi
  expect_output plain "$work/plain.txt" \
    "Not signed in: there is no terminal to ask for an auth code. Sign in with: urnetwork login" \
    "Mode: neither (nothing is routed or shared, as in the apps). Change it with: urnetwork mode lan-vpn|provider|both"
  if [ "$(grep -c 'urnetwork mode lan-vpn|provider|both' "$work/plain.txt")" = 1 ]; then
    pass "plain: one line says how to change the mode"
  else
    fail_check "plain: the line on changing the mode is missing or repeated"
  fi
  expect_state plain "$(state "$c")" "installed=$(pkg_version $pm "$v1")" "jwt=" "vpn=0" "provide=never" "cron=1"

  echo "== 4. refusals"
  start "$release" "$tag-refusals"
  d="$started"
  for feed in bad-key bad-index bad-package missing; do
    set +e
    docker exec "$d" /bin/sh -c "wget -qO- http://feed/install/$feed.sh | sh -s -- --mode both" > "$work/$feed.txt" 2>&1
    status=$?
    set -e
    if [ "$status" = 1 ]; then pass "$feed: the installer exits 1"; else fail_check "$feed: exit $status"; cat "$work/$feed.txt"; fi
    case "$feed" in
      bad-package) expect_output "$feed" "$work/$feed.txt" "did not install urnetwork" ;;
      missing)
        expect_output "$feed" "$work/$feed.txt" "cannot download" "nothing was installed"
        if grep -qF "does not verify" "$work/$feed.txt"; then
          fail_check "$feed: a feed that is not there is reported as a bad signature"
        else
          pass "$feed: not reported as a bad signature"
        fi
        ;;
      *) expect_output "$feed" "$work/$feed.txt" "does not verify against the pinned key" "nothing was installed" ;;
    esac
    expect_state "$feed" "$(state "$d")" "installed=" "version=" "feed=" "key=no" "cron=0"
  done

  echo "== 5. updates through the package manager"
  # the feed moves on to v2
  # shellcheck disable=SC2046
  tests/make-test-feed.sh "$www/good/openwrt" "$work/keys" $(pkgs "$v2") >/dev/null
  if docker exec "$a" /usr/bin/urnetwork update --auto > "$work/update.txt" 2>&1; then
    pass "update: urnetwork update --auto exits 0"
  else
    fail_check "update: urnetwork update --auto failed"; cat "$work/update.txt"
  fi
  expect_output update "$work/update.txt" "Updated URnetwork from $(pkg_version $pm "$v1") to $(pkg_version $pm "$v2")."
  expect_state update "$(state "$a")" "installed=$(pkg_version $pm "$v2")" "version=$v2" "jwt=e2e-jwt" "vpn=1" "provide=always" \
    "feed=$feed_line" "key=yes" "cron=1"
  docker exec "$b" /usr/bin/urnetwork set auto-update off > /dev/null 2>&1 || true
  docker exec "$b" /usr/bin/urnetwork update --auto > "$work/off.txt" 2>&1 || true
  expect_output auto-update-off "$work/off.txt" "Automatic updates are off (urnetwork set auto-update on)."
  expect_state auto-update-off "$(state "$b")" "installed=$(pkg_version $pm "$v1")"
  docker exec "$b" /usr/bin/urnetwork update > "$work/manual.txt" 2>&1 || true
  expect_state manual-update "$(state "$b")" "installed=$(pkg_version $pm "$v2")"
  if [ "$pm" = apk ]; then docker exec "$a" apk del urnetwork >/dev/null 2>&1; else docker exec "$a" opkg remove urnetwork >/dev/null 2>&1; fi
  expect_state remove "$(state "$a")" "installed=" "feed=" "key=no" "cron=0"
  for x in "$a" "$b" "$c" "$d"; do docker rm -f "$x" >/dev/null 2>&1 || true; done
done

if [ "$failures" -gt 0 ]; then
  echo "OPENWRT INSTALLER TEST FAILED: $failures check(s)"
  exit 1
fi
echo "OPENWRT INSTALLER TEST PASSED (${releases[*]})"
