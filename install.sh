#!/bin/sh
# SPDX-License-Identifier: MPL-2.0
#
# URnetwork for OpenWrt, the one-line installer. ur.io serves this file at
# https://ur.io/install/openwrt.sh; on the router, over SSH:
#
#   wget -qO- https://ur.io/install/openwrt.sh | sh
#
# It adds the signed URnetwork package feed and its key the OpenWrt way
# (opkg: /etc/opkg/urnetwork.conf and the usign key in /etc/opkg/keys; apk:
# /etc/apk/repositories.d/urnetwork.list and /etc/apk/keys/urnetwork.pem) and
# installs the urnetwork package from it with the router's own package manager
# (apk on OpenWrt 25.12 and the snapshots, opkg on 24.10), which checks the
# feed's signature and the package's checksum as it does for OpenWrt's own
# packages. Then it signs the router in and asks what the router should do:
# route its LAN through URnetwork, provide, both or neither. Updates come from
# the same feed: the package runs `urnetwork update --auto` every day (to stop
# it: urnetwork set auto-update off).
#
# For a scripted install, flags go after `sh -s --`:
#
#   wget -qO- https://ur.io/install/openwrt.sh | sh -s -- --auth-code <code> --mode both
#
#   --auth-code <code>  the auth code to sign in with, from the URnetwork app
#                       or ur.io (Account > Settings)
#   --mode <mode>       lan-vpn, provider, both or neither
#
# Without a terminal the installer asks nothing: no auth code means no sign-in
# (urnetwork login later), and no --mode means neither, the apps' default.
#
# Before it changes anything it downloads the feed's index and checks the
# signature against the key pinned below; the package manager then checks it
# again. Any check that fails stops the install with a plain message, and the
# feed and key it added are taken away again. The package carries the same
# feed and key (urnetwork/openwrt router/feed.go) and keeps them on every
# upgrade.
#
# The whole script is the function main, and its last line calls it, so a
# download cut short runs nothing.

main() {
	# What this script trusts: the feed, and its keys. usign_key is the base64
	# line of the usign public key (opkg); apk_key is the base64 of the ECDSA
	# P-256 public key's DER (apk), the body of its PEM file. Until both are
	# set the feed is not open, and the script refuses.
	feed_base='https://apt.ur.io/openwrt'
	usign_key='RWRaHf6v8+iHQ+2ZSY24hHk37lOJ0c3OP/hgeQA8GDnHL4y1plXBYdQa'
	apk_key='MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEAQCBQLK5drIwhyQ9orpyu3PPr3LFLFWklf+ehv3IzUA1FMdk2vBsCPqsDtif71TPiTri5rQTJ+pVj60wdSHLxQ=='

	set -u
	umask 022
	LC_ALL=C
	export LC_ALL

	say() {
		printf '%s\n' "$*"
	}
	# before the package is installed
	refuse() {
		printf 'urnetwork install: %s\n' "$*" >&2
		printf 'urnetwork install: nothing was installed\n' >&2
		exit 1
	}
	# after it
	fail() {
		printf 'urnetwork install: %s\n' "$*" >&2
		exit 1
	}
	usage() {
		say "usage: wget -qO- https://ur.io/install/openwrt.sh | sh -s -- [--auth-code <code>] [--mode lan-vpn|provider|both|neither]"
	}

	auth_code=
	mode=
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--auth-code)
			[ "$#" -ge 2 ] || refuse "--auth-code needs a value"
			auth_code=$2
			shift 2
			;;
		--auth-code=*)
			auth_code=${1#--auth-code=}
			shift
			;;
		--mode)
			[ "$#" -ge 2 ] || refuse "--mode needs a value"
			mode=$2
			shift 2
			;;
		--mode=*)
			mode=${1#--mode=}
			shift
			;;
		-h | --help)
			usage
			exit 0
			;;
		*)
			refuse "unknown option $1 ($(usage))"
			;;
		esac
	done
	case "$mode" in
	'' | lan-vpn | provider | both | neither) ;;
	*) refuse "--mode is lan-vpn, provider, both or neither, not $mode" ;;
	esac

	[ "$(id -u)" = 0 ] || refuse "run it as root"
	# OpenWrt's version file. Firmware based on OpenWrt under another name has it
	# too, with its own DISTRIB_ID: it goes on below, on a known architecture.
	other_name=
	if ! grep -q "^DISTRIB_ID='OpenWrt'" /etc/openwrt_release 2>/dev/null; then
		grep -q '^DISTRIB_ID=' /etc/openwrt_release 2>/dev/null || refuse "this router does not run OpenWrt"
		# the name is shown, so: printable ASCII only, without its quotes, 40 at most
		other_name=$(sed -n 's/^DISTRIB_ID=//p' /etc/openwrt_release | head -n 1 | tr -cd ' -~' |
			sed "s/^[\"']//; s/[\"']\$//" | cut -c 1-40)
		case "$other_name" in
		OpenWrt) other_name= ;;
		'') other_name=unknown ;;
		esac
	fi
	if [ -z "$usign_key" ] || [ -z "$apk_key" ]; then
		refuse "the URnetwork package feed for OpenWrt is not open yet; install the package by hand: https://ur.io/install/openwrt"
	fi

	# the terminal to ask on: stdin is this script when piped into sh
	tty=
	if (exec </dev/tty) 2>/dev/null; then
		tty=/dev/tty
	fi

	if command -v apk >/dev/null 2>&1; then
		pm=apk
		arch=$(head -n 1 /etc/apk/arch 2>/dev/null)
	elif command -v opkg >/dev/null 2>&1; then
		pm=opkg
		arch=$(sed -n "s/^DISTRIB_ARCH='\(.*\)'\$/\1/p" /etc/openwrt_release)
	else
		refuse "this router has neither apk nor opkg"
	fi
	case "$arch" in
	'' | *[!A-Za-z0-9_.-]*) refuse "this router's package architecture is unknown ('$arch')" ;;
	esac
	if [ -n "$other_name" ]; then
		# the architectures a release has packages for (scripts/openwrt-arches.sh)
		case "$arch" in
		aarch64_cortex-a53 | aarch64_cortex-a72 | aarch64_cortex-a76 | aarch64_generic | \
			arm_cortex-a5_vfpv4 | arm_cortex-a7 | arm_cortex-a7_neon-vfpv4 | arm_cortex-a7_vfpv4 | \
			arm_cortex-a8_vfpv3 | arm_cortex-a9_neon | arm_cortex-a9_vfpv3-d16 | arm_cortex-a15_neon-vfpv4 | \
			x86_64 | i386_pentium4 | \
			mipsel_24kc | mipsel_24kc_24kf | mipsel_74kc | mipsel_mips32 | \
			mips_24kc | mips_4kec | mips_mips32 | \
			mips64el_mips64r2 | mips64_mips64r2 | mips64_octeonplus) ;;
		*) refuse "this router's package architecture is unknown ('$arch')" ;;
		esac
		say "This firmware is based on OpenWrt but uses another name ($other_name). We haven't tested the installer on it."
	fi

	tmp=$(mktemp -d /tmp/urnetwork-install.XXXXXX) || refuse "cannot make a directory in /tmp"
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM

	fetch() {
		wget -q -T 30 -O "$2" "$1" 2>/dev/null
	}
	# show <log>: a command's output, indented
	show() {
		sed 's/^/  /' "$1" >&2
	}

	if [ "$pm" = opkg ]; then
		feed=$feed_base/opkg/$arch
		say "Checking the URnetwork package feed for $arch ($feed)..."
		fetch "$feed/Packages.gz" "$tmp/Packages.gz" ||
			refuse "cannot download $feed/Packages.gz: URnetwork may have no package for $arch, or the router cannot reach $feed_base"
		fetch "$feed/Packages.sig" "$tmp/Packages.sig" || refuse "cannot download $feed/Packages.sig"
		printf 'untrusted comment: urnetwork openwrt feed\n%s\n' "$usign_key" >"$tmp/urnetwork.pub"
		fingerprint=$(usign -F -p "$tmp/urnetwork.pub") || refuse "usign cannot read the pinned feed key"
		if ! mkdir "$tmp/keys" || ! cp "$tmp/urnetwork.pub" "$tmp/keys/$fingerprint"; then
			refuse "cannot write to $tmp"
		fi
		gunzip -c "$tmp/Packages.gz" >"$tmp/Packages" 2>/dev/null || refuse "the feed's index is not gzip"
		usign -V -q -P "$tmp/keys" -m "$tmp/Packages" -x "$tmp/Packages.sig" ||
			refuse "the feed's index does not verify against the pinned key, so it is not URnetwork's: refused"
		grep -q '^Package: urnetwork$' "$tmp/Packages" || refuse "the feed has no urnetwork package for $arch"

		key_file=/etc/opkg/keys/$fingerprint
		feed_file=/etc/opkg/urnetwork.conf
		installed() { opkg list-installed urnetwork 2>/dev/null | grep -q '^urnetwork '; }
	else
		feed=$feed_base/apk/$arch/packages.adb
		say "Checking the URnetwork package feed for $arch ($feed)..."
		mkdir "$tmp/keys" || refuse "cannot write to $tmp"
		{
			say '-----BEGIN PUBLIC KEY-----'
			printf '%s\n' "$apk_key" | awk '{ for (i = 1; i <= length($0); i += 64) print substr($0, i, 64) }'
			say '-----END PUBLIC KEY-----'
		} >"$tmp/keys/urnetwork.pem" || refuse "cannot write to $tmp"
		# apk offers a package from an index only when its signature verifies;
		# here with the pinned key alone. apk reads a remote index only from
		# its cache, which update fills.
		feed_only() {
			apk --keys-dir "$tmp/keys" --repositories-file /dev/null --repository "$feed" "$@"
		}
		feed_only update >"$tmp/check.log" 2>&1
		feed_only policy urnetwork >"$tmp/policy" 2>&1
		if ! offers "$tmp/policy" "$feed"; then
			show "$tmp/check.log"
			if grep -q 'UNTRUSTED' "$tmp/check.log" "$tmp/policy"; then
				refuse "the feed's index does not verify against the pinned key, so it is not URnetwork's: refused"
			fi
			refuse "cannot download $feed: URnetwork may have no package for $arch, or the router cannot reach $feed_base"
		fi

		key_file=/etc/apk/keys/urnetwork.pem
		feed_file=/etc/apk/repositories.d/urnetwork.list
		installed() { apk info -e urnetwork >/dev/null 2>&1; }
	fi

	# Add the key and the feed. If the package does not install, take away
	# what this run added.
	had_key=
	had_feed=
	was_installed=
	[ -e "$key_file" ] && had_key=1
	[ -e "$feed_file" ] && had_feed=1
	installed && was_installed=1
	undo() {
		if [ -z "$was_installed" ] && ! installed; then
			[ -n "$had_key" ] || rm -f "$key_file"
			[ -n "$had_feed" ] || rm -f "$feed_file"
		fi
	}
	mkdir -p "${key_file%/*}" "${feed_file%/*}" || refuse "cannot write to /etc"
	if [ "$pm" = opkg ]; then
		cp "$tmp/urnetwork.pub" "$key_file" && printf 'src/gz urnetwork %s\n' "$feed" >"$feed_file"
	else
		cp "$tmp/keys/urnetwork.pem" "$key_file" && printf '%s\n' "$feed" >"$feed_file"
	fi || {
		undo
		refuse "cannot write $key_file and $feed_file"
	}

	# A download that fails on the way (a router's uplink, a mirror) is tried
	# again: the lists are read again and the install repeated, three times
	# in all. A package that does not match the signed index fails each time.
	if [ "$pm" = opkg ]; then
		# opkg's status counts any feed it could not reach; the URnetwork
		# feed's own list is checked instead: opkg deletes it when its
		# signature does not verify
		lists_dir=$(awk '$1 == "lists_dir" { print $3 }' /etc/opkg.conf 2>/dev/null)
		update_lists() {
			say "Updating the package lists (opkg update)..."
			opkg update >"$tmp/update.log" 2>&1
			[ -s "${lists_dir:-/var/opkg-lists}/urnetwork" ]
		}
		install_package() {
			say "Installing urnetwork (opkg install urnetwork)..."
			opkg install urnetwork >"$tmp/install.log" 2>&1 && installed
		}
	else
		update_lists() {
			say "Updating the package lists (apk update)..."
			apk update >"$tmp/update.log" 2>&1
			apk policy urnetwork >"$tmp/policy" 2>&1
			offers "$tmp/policy" "$feed"
		}
		install_package() {
			say "Installing urnetwork (apk add urnetwork)..."
			apk add --upgrade urnetwork >"$tmp/install.log" 2>&1 && installed
		}
	fi
	tries=1
	while :; do
		if ! update_lists; then
			if [ "$tries" -ge 3 ]; then
				show "$tmp/update.log"
				undo
				refuse "$pm could not download the URnetwork feed's index, or refused it because its signature did not verify (above)"
			fi
		elif install_package; then
			break
		elif [ "$tries" -ge 3 ]; then
			show "$tmp/install.log"
			undo
			fail "$pm did not install urnetwork (above); a package that does not match the signed index is refused"
		fi
		tries=$((tries + 1))
		say "Trying again in 10 seconds ($tries of 3)..."
		sleep 10
	done
	command -v urnetwork >/dev/null 2>&1 || fail "the package is installed, yet there is no urnetwork command"
	version=$(urnetwork version 2>/dev/null)
	say "URnetwork $version is installed. It updates itself from the signed feed every day (urnetwork set auto-update off stops that)."

	# Sign in.
	state_dir=$(uci -q get urnetwork.main.state_dir 2>/dev/null)
	state_dir=${state_dir:-/etc/urnetwork}
	login() {
		printf '%s\n' "$1" | urnetwork login >"$tmp/login.log" 2>&1
	}
	if [ -n "$auth_code" ]; then
		if ! login "$auth_code"; then
			show "$tmp/login.log"
			fail "the package is installed, but the router is not signed in (above). Sign in with: urnetwork login"
		fi
		say "Signed in."
	elif [ -s "$state_dir/jwt" ]; then
		say "This router is already signed in (urnetwork logout signs it out)."
	elif [ -n "$tty" ]; then
		tries=0
		while :; do
			printf 'Auth code (from the URnetwork app, or ur.io > Account > Settings), or Enter to sign in later: ' >"$tty"
			code=
			IFS= read -r code <"$tty" || code=
			code=$(printf '%s' "$code" | tr -d ' \t\r')
			if [ -z "$code" ]; then
				say "Not signed in. Sign in later with: urnetwork login"
				break
			fi
			if login "$code"; then
				say "Signed in."
				break
			fi
			show "$tmp/login.log"
			tries=$((tries + 1))
			if [ "$tries" -ge 3 ]; then
				say "Not signed in. Sign in later with: urnetwork login"
				break
			fi
		done
	else
		say "Not signed in: there is no terminal to ask for an auth code. Sign in with: urnetwork login"
	fi

	# What the router does. Asked with no answer preselected; without a
	# terminal and without --mode it is neither, the apps' default.
	if [ -z "$mode" ]; then
		if [ -n "$tty" ]; then
			{
				say ""
				say "What should this router do with URnetwork?"
				say "  1) LAN VPN: route the devices on this router's LAN through URnetwork"
				say "  2) Provider: share this router's internet connection with URnetwork"
				say "  3) Both: LAN VPN and provider"
				say "  4) Neither: no LAN VPN and no providing"
			} >"$tty"
			while [ -z "$mode" ]; do
				printf 'Choose 1, 2, 3 or 4: ' >"$tty"
				answer=
				if ! IFS= read -r answer <"$tty"; then
					mode=neither
					say "Mode: neither (no answer). Change it with: urnetwork mode lan-vpn|provider|both"
					break
				fi
				case "$(printf '%s' "$answer" | tr -d ' \t\r')" in
				1) mode=lan-vpn ;;
				2) mode=provider ;;
				3) mode=both ;;
				4) mode=neither ;;
				esac
			done
		else
			mode=neither
			say "Mode: neither (nothing is routed or shared, as in the apps). Change it with: urnetwork mode lan-vpn|provider|both"
		fi
	fi
	if ! urnetwork mode "$mode" >"$tmp/mode.log" 2>&1; then
		show "$tmp/mode.log"
		fail "the package is installed, but the mode $mode is not set (above). Set it with: urnetwork mode $mode"
	fi
	say "Mode: $mode."

	say ""
	say "Done. urnetwork status shows what the router does; urnetwork mode changes it; urnetwork set help lists the settings."
}

# offers <apk policy output> <index>: apk lists the index among the places it
# offers urnetwork from, which it does only for an index whose signature
# verified
offers() {
	awk -v index_url="$2" '{ sub(/^[ \t]+/, ""); sub(/[ \t]+$/, "") } $0 == index_url { found = 1 } END { exit !found }' "$1"
}

main "$@"
