#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
#
# Which systems install.sh runs on, without network or Docker: OpenWrt, and
# firmware based on OpenWrt under another name, which needs OpenWrt's version
# file, apk or opkg and an architecture the release is built for. A test copy of
# the installer, differing only in the root of its /etc and /var paths, runs
# against a made-up root with stand-ins for the router's commands. test.sh runs
# it.
#
#   tests/openwrt-firmware.sh                  # with sh
#   TEST_SH=dash tests/openwrt-firmware.sh     # with another shell
set -u

here="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/openwrt-firmware.XXXXXXXX")" || exit 1
trap 'rm -rf "$work"' EXIT
test_sh="$(command -v "${TEST_SH:-sh}")" || { echo "openwrt-firmware: no ${TEST_SH:-sh}" >&2; exit 1; }
# shellcheck source=scripts/openwrt-arches.sh
. "$here/scripts/openwrt-arches.sh"

passes=0
failures=0
pass() { passes=$((passes + 1)); }
fail_check() {
	echo "FAIL: $case_name: $*"
	failures=$((failures + 1))
}

# The stand-ins, written once and linked into each router's PATH (a new script
# per router is slow to start on macOS). They find the router in $ROOT.
stubs="$work/stubs"
mkdir "$stubs"
# stub <name>: its body on stdin
stub() {
	{
		echo "#!$test_sh"
		cat
	} >"$stubs/$1"
	chmod +x "$stubs/$1"
}
ln_bin="$(command -v ln)"
stub id <<'END'
echo 0
END
stub sleep <<'END'
exit 0
END
stub wget <<'END'
while [ "$#" -gt 1 ]; do
	[ "$1" = -O ] && out=$2
	shift
done
case "$1" in
*/Packages.gz) cp "$ROOT/Packages.gz" "$out" ;;
*) echo signature >"$out" ;;
esac
END
# the signature checks fail when the router has a file "untrusted"
stub usign <<'END'
[ "$1" = -F ] && { echo 0123456789abcdef; exit 0; }
[ ! -e "$ROOT/untrusted" ]
END
stub urnetwork <<'END'
exit 0
END
stub apk <<END
feed=
[ ! -e "\$ROOT/etc/apk/repositories.d/urnetwork.list" ] || feed=\$(cat "\$ROOT/etc/apk/repositories.d/urnetwork.list")
while [ "\$#" -gt 0 ]; do
	case "\$1" in
	--repository) feed=\$2; shift 2 ;;
	--keys-dir | --repositories-file) shift 2 ;;
	*) break ;;
	esac
done
case "\$1" in
update) [ ! -e "\$ROOT/untrusted" ] || echo 'UNTRUSTED signature' ;;
policy) [ -e "\$ROOT/untrusted" ] || echo "  \$feed" ;;
add) "$ln_bin" -s "$stubs/urnetwork" "\$ROOT/bin/urnetwork" && : >"\$ROOT/installed" ;;
info) [ -e "\$ROOT/installed" ] ;;
esac
END
stub opkg <<END
case "\$1" in
update) mkdir -p "\$ROOT/var/opkg-lists" && echo list >"\$ROOT/var/opkg-lists/urnetwork" ;;
install) "$ln_bin" -s "$stubs/urnetwork" "\$ROOT/bin/urnetwork" && : >"\$ROOT/installed" ;;
list-installed) [ ! -e "\$ROOT/installed" ] || echo 'urnetwork - 1' ;;
esac
END

# the rest of the PATH: the system tools the installer uses and the stand-ins
# every router has
tools="$work/tools"
mkdir "$tools"
for tool in awk cat chmod cp cut grep gunzip head mkdir mktemp rm sed tr; do
	ln -s "$(command -v "$tool")" "$tools/$tool"
done
for tool in id sleep wget usign; do
	ln -s "$stubs/$tool" "$tools/$tool"
done

# new_router <name> <apk|opkg|none> <arch>: a root without /etc/openwrt_release,
# and its own package manager
new_router() {
	case_name=$1
	root="$work/$1"
	bin="$root/bin"
	mkdir -p "$bin" "$root/etc/apk" "$root/etc/opkg"
	# the feed: an opkg index that names the package
	echo 'Package: urnetwork' | gzip -c >"$root/Packages.gz"
	case "$2" in
	apk)
		echo "$3" >"$root/etc/apk/arch"
		ln -s "$stubs/apk" "$bin/apk"
		;;
	opkg) ln -s "$stubs/opkg" "$bin/opkg" ;;
	esac
}

# release <line>...: the router's /etc/openwrt_release
release() {
	printf '%s\n' "$@" >"$root/etc/openwrt_release"
}
# derived <name> <arch>: the file of a firmware with its own name
derived() {
	release "DISTRIB_ID='$1'" "DISTRIB_RELEASE='24.10.8'" "DISTRIB_ARCH='$2'"
}

run_installer() {
	sed -e "s|/var/|$root/var/|g" -e "s|/etc/|$root/etc/|g" "$here/install.sh" >"$root/install.sh"
	(cd "$root" && ROOT="$root" PATH="$bin:$tools" "$test_sh" "$root/install.sh" --auth-code code --mode neither) >"$root/out" 2>&1
	status=$?
}

untested="This firmware is based on OpenWrt but uses another name"
sentence() { printf '%s\n' "$untested ($1). We haven't tested the installer on it."; }

has() { grep -qF -- "$1" "$root/out"; }

# installs [<name>]: the install completes; with a name it says the firmware of
# that name is untested, without one it says nothing of the kind
installs() {
	run_installer
	if [ "$status" = 0 ] && [ -e "$root/installed" ] && has "Done."; then pass; else
		fail_check "did not install (exit $status): $(cat "$root/out")"
	fi
	if [ "$#" = 0 ]; then
		if has "$untested"; then fail_check "calls OpenWrt untested"; else pass; fi
	else
		if grep -qxF -- "$(sentence "$1")" "$root/out"; then pass; else
			fail_check "want \"$(sentence "$1")\", have: $(cat "$root/out")"
		fi
	fi
}

# refuses <message>: exit 1 with that message, nothing installed, no feed or key
refuses() {
	run_installer
	if [ "$status" = 1 ] && has "urnetwork install: $1" && has "nothing was installed"; then pass; else
		fail_check "want exit 1 and \"$1\", have exit $status: $(cat "$root/out")"
	fi
	left=
	for f in "$root/installed" "$root/etc/opkg/urnetwork.conf" "$root/etc/opkg/keys/0123456789abcdef" \
		"$root/etc/apk/repositories.d/urnetwork.list" "$root/etc/apk/keys/urnetwork.pem"; do
		[ ! -e "$f" ] || left="$left $f"
	done
	if [ -z "$left" ]; then pass; else fail_check "left behind:$left"; fi
}

no_openwrt="this router does not run OpenWrt"
unknown_arch="this router's package architecture is unknown"

for p in apk opkg; do
	new_router "openwrt-$p" $p aarch64_cortex-a53
	derived OpenWrt aarch64_cortex-a53
	installs

	# OpenWrt itself is not held to the list: the feed answers for it
	new_router "openwrt-other-arch-$p" $p riscv64_riscv64
	derived OpenWrt riscv64_riscv64
	installs

	new_router "derived-$p" $p aarch64_cortex-a53
	release "DISTRIB_ID='RouteRich'" "DISTRIB_RELEASE='24.10.8'" "DISTRIB_REVISION='r29233-443ec4032a'" \
		"DISTRIB_TARGET='mediatek/filogic'" "DISTRIB_ARCH='aarch64_cortex-a53'" \
		"DISTRIB_DESCRIPTION='RouteRich 24.10.8 r29233-443ec4032a RR-3.12.4'" "DISTRIB_TAINTS=''"
	installs RouteRich

	new_router "derived-unknown-arch-$p" $p riscv64_riscv64
	derived RouteRich riscv64_riscv64
	refuses "$unknown_arch ('riscv64_riscv64')"
	if has "$untested"; then fail_check "announces an install it refuses"; else pass; fi

	new_router "derived-untrusted-feed-$p" $p aarch64_cortex-a53
	derived RouteRich aarch64_cortex-a53
	: >"$root/untrusted"
	refuses "the feed's index does not verify against the pinned key"

	new_router "no-version-file-$p" $p aarch64_cortex-a53
	refuses "$no_openwrt"
done

# every architecture the release is built for
for goarch in $OPENWRT_GOARCHES; do
	for arch in $(openwrt_arches "$goarch"); do
		new_router "derived-$arch" apk "$arch"
		derived RouteRich "$arch"
		installs RouteRich
	done
done

new_router derived-no-package-manager none aarch64_cortex-a53
derived RouteRich aarch64_cortex-a53
refuses "this router has neither apk nor opkg"

new_router derived-no-arch opkg x
release "DISTRIB_ID='RouteRich'"
refuses "$unknown_arch ('')"

new_router empty-version-file apk aarch64_cortex-a53
: >"$root/etc/openwrt_release"
refuses "$no_openwrt"

new_router other-file apk aarch64_cortex-a53
release 'NAME="Debian GNU/Linux"' 'ID=debian' '# DISTRIB_ID=OpenWrt'
refuses "$no_openwrt"

# name_case <case> <the file's DISTRIB_ID line> [<name shown>]
name_case() {
	new_router "$1" apk aarch64_cortex-a53
	release "$2"
	if [ "$#" = 2 ]; then installs; else installs "$3"; fi
}
name_case double-quotes 'DISTRIB_ID="Route Rich"' 'Route Rich'
name_case no-quotes 'DISTRIB_ID=iStoreOS' 'iStoreOS'
name_case openwrt-double-quotes 'DISTRIB_ID="OpenWrt"'
name_case openwrt-no-quotes 'DISTRIB_ID=OpenWrt'
name_case openwrt-lower-case "DISTRIB_ID='openwrt'" 'openwrt'
name_case openwrt-prefix "DISTRIB_ID='OpenWrtPlus'" 'OpenWrtPlus'
name_case empty-name "DISTRIB_ID=''" 'unknown'
name_case apostrophe "DISTRIB_ID='Bob's OS'" "Bob's OS"
name_case crlf "$(printf "DISTRIB_ID='RouteRich'\r")" 'RouteRich'
name_case control-characters "$(printf "DISTRIB_ID='Ro\033[2Jute\007\tR\r'")" 'Ro[2JuteR'
name_case non-ascii "$(printf "DISTRIB_ID='\303\251X\302\233'")" 'X'
name_case long-name "DISTRIB_ID='0123456789012345678901234567890123456789TAIL'" '0123456789012345678901234567890123456789'
name_case format-characters "DISTRIB_ID='%s%n\\n\\033'" '%s%n\n\033'
# shellcheck disable=SC2016 # the file's text, not to be expanded
name_case shell-characters 'DISTRIB_ID='\''$(: >ran)`: >ran`;*'\''' '$(: >ran)`: >ran`;*'
if [ -e "$root/ran" ]; then fail_check "ran a command from the file"; else pass; fi

case_name="arch-list"
listed=$(sed -n '/the architectures a release has packages for/,/refuse/p' "$here/install.sh" |
	sed '1,2d;$d' | tr '|\\)' '   ' | sed 's/;;//' | tr -s ' \t' '\n' | grep . | sort)
built=$(for goarch in $OPENWRT_GOARCHES; do openwrt_arches "$goarch"; done | tr ' ' '\n' | sort)
if [ "$listed" = "$built" ]; then pass; else
	fail_check "install.sh's list is not scripts/openwrt-arches.sh: $(echo "$listed" | tr '\n' ' ')"
fi

if [ "$failures" -gt 0 ]; then
	echo "openwrt-firmware: $failures failed, $passes passed"
	exit 1
fi
echo "openwrt-firmware: $passes checks passed"
