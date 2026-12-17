# URnetwork for OpenWrt

URnetwork on an OpenWrt router: route all LAN clients, or the ones you
choose, through the URnetwork decentralized VPN, and optionally share the
router's connection with the network (provider mode). The router's own
traffic never enters the tunnel.

One program, `urnetwork`, does both halves, after the
[linux](https://github.com/urnetwork/linux) app's `urnetworkd`: `urnetwork
daemon` runs under procd and owns the URnetwork device (the
[sdk](https://github.com/urnetwork/sdk)'s `DeviceLocal`), the tunnel and the
LAN routing, and the other commands talk to it over a control socket
(`/var/run/urnetwork/control.sock`, newline JSON, the linux daemon's
`hello` and `status` verbs and field names).

## Requirements

- OpenWrt 24.10 or newer with fw4 (nftables), including 25.12 and the
  snapshots, on aarch64, ARMv7, x86_64, i386, MIPS or MIPS64. (ARMv5 and
  ARMv6 targets cannot run the ARMv7 build, nor can `arm_cortex-a9`, whose
  bcm53xx routers have no FPU.)
- About 50 MB of storage (the binary is about 46 MB; a release download is
  about 16 MB), so a router with large flash, NAND or a USB drive for the
  overlay; and 128 MB of RAM or more. The sdk's memory target is `memory_mb`
  (48 by default).
- Packages: `kmod-tun`, `ip-full`, `ca-bundle`, `firewall4` (apk or opkg
  installs them).

## Install

On the router, over SSH:

```sh
wget -qO- https://ur.io/install/openwrt.sh | sh
```

The installer ([install.sh](install.sh); ur.io serves a copy) finds the
router's package manager (apk on OpenWrt 25.12 and the snapshots, opkg on
24.10) and its package architecture, adds URnetwork's signed package feed and
its key the OpenWrt way, and installs `urnetwork` from the feed with that
package manager, which checks the feed's signature and the package's checksum
as it does for OpenWrt's own packages. Then it asks for an auth code and signs
the router in, and asks what the router should do, with no answer
preselected: LAN VPN, provider, both or neither. It refuses, with a plain
message and nothing installed, when the feed's signature does not verify
against the key it carries.

For a scripted install, the auth code and the mode go after `sh -s --`
(`--mode` is `lan-vpn`, `provider`, `both` or `neither`):

```sh
wget -qO- https://ur.io/install/openwrt.sh | sh -s -- --auth-code <auth code> --mode lan-vpn
```

With no terminal and no `--mode`, the mode is `neither` (nothing routed or
shared, as in the apps), and the installer says how to change it. The feed
opens with the first release published to it; until then the installer says
so, and the packages install by hand as below.

### The signed package feed

`https://apt.ur.io/openwrt` (`router/feed.go`), one directory per package
architecture:

| | |
|---|---|
| `opkg/<arch>/` | `Packages`, `Packages.gz`, `Packages.sig` (usign, Ed25519) and the `.ipk` |
| `apk/<arch>/` | `packages.adb` (the apk v3 index, signed with an ECDSA P-256 key) and the `.apk` |

The URnetwork release program publishes each release there from the
nightly's packages, after checking them against GitHub's digests and the
build machine's signed `BUILDER-SHA256SUMS`, and only when the installer and
this package pin its keys. The package adds the same feed and key after every
install and upgrade (`urnetwork feed setup`, from its postinst: on opkg
`/etc/opkg/urnetwork.conf` and `/etc/opkg/keys/<key number>`, on apk
`/etc/apk/repositories.d/urnetwork.list` and `/etc/apk/keys/urnetwork.pem`),
so a package installed by hand updates from the feed as well; removing the
package takes them away (`urnetwork feed remove`).

### Updates

A daily job in root's crontab runs `urnetwork update --auto`: the package
manager reads only the URnetwork feed's index, checks its signature, and
upgrades only `urnetwork` (when a new version needs a package that is not
installed yet, it reads every feed and tries again). The daemon restarts on
the new version and keeps its settings and sign-in. `urnetwork update` does
it now. To stop the daily update:

```sh
urnetwork set auto-update off
```

### By hand

Every [release](https://github.com/urnetwork/openwrt/releases) of this
repository has the packages, one per OpenWrt package architecture:
`urnetwork_<version>_<arch>.apk` for OpenWrt 25.12 and the snapshots, whose
package manager is apk, and `urnetwork_<version>_<arch>.ipk` for OpenWrt 24.10
(opkg), where `<version>` is `<yyyy.m.d>-<code>`. The release carries them in
two archives, `urnetwork-openwrt-<version>-apk.tar` and
`urnetwork-openwrt-<version>-ipk.tar` (a few hundred MB each), and its signed
`SHA256SUMS` lists the sha256 of every package in them. The package feed
serves each package by itself:

- apk: `https://apt.ur.io/openwrt/apk/<arch>/urnetwork-<yyyy.m.d>-r<code>.apk`
- opkg: `https://apt.ur.io/openwrt/opkg/<arch>/urnetwork_<version>_<arch>.ipk`

On OpenWrt 25.12 or a snapshot, `cat /etc/apk/arch` shows the router's
architecture (for example `aarch64_generic`). Download that package to the
router, or copy it there from a computer (`scp -O <file> root@<router>:/tmp/`),
and install it. A package by itself is not signed with an OpenWrt key (the
feed's index is), so apk needs `--allow-untrusted`; `sha256sum` of the file
should match the line for `urnetwork_<version>_<arch>.apk` in the release's
`SHA256SUMS`.

```sh
wget -O /tmp/urnetwork.apk https://apt.ur.io/openwrt/apk/<arch>/urnetwork-<yyyy.m.d>-r<code>.apk
sha256sum /tmp/urnetwork.apk
apk update
apk add --allow-untrusted /tmp/urnetwork.apk
```

On OpenWrt 24.10, `opkg print-architecture` shows the architecture:

```sh
wget -O /tmp/urnetwork_<version>_<arch>.ipk https://apt.ur.io/openwrt/opkg/<arch>/urnetwork_<version>_<arch>.ipk
sha256sum /tmp/urnetwork_<version>_<arch>.ipk
opkg update
opkg install /tmp/urnetwork_<version>_<arch>.ipk
```

A newer package installs over an older one the same way; the daemon restarts
on the new binary and `/etc/config/urnetwork` keeps your settings.

The package adds the `urnetwork` firewall zone (the tunnel device `urnet0`,
masquerading and MSS clamping, nothing accepted in from it) with forwarding
from `lan`, and enables the service.

To build the package in the OpenWrt SDK or an image, add this repository as a
feed:

```sh
echo "src-git urnetwork https://github.com/urnetwork/openwrt.git" >> feeds.conf
./scripts/feeds update urnetwork && ./scripts/feeds install urnetwork
make package/urnetwork/compile
```

The feed package installs the official prebuilt binary for the target's CPU
family; it does not compile it. It downloads the release's
`urnetwork-openwrt-<version>-feed-sources.tar` (every CPU family's
`urnetwork-openwrt-<version>-linux-<goarch>.tar.gz`, in one archive) and takes
the family's archive from it, each checked by its sha256 in
`package/urnetwork/version.mk`. The URnetwork sdk needs Go 1.27.4 and builds
from sibling checkouts of its modules (the replace directives in `go.mod`),
which the OpenWrt toolchain does not provide. `scripts/update-feed.sh
<version>` points the feed at a published release, from its `SHA256SUMS`
(releases published before the archives, with a file per architecture, have
no feed-sources archive and are refused).

## Sign in

Get an auth code from your URnetwork app or your account page on
[ur.io](https://ur.io), then on the router:

```sh
urnetwork login <auth code>
urnetwork status
```

The auth code signs the router in to your account, and the daemon then adds
the router to the account as one of its devices, named after the router's
host name. A router that only provides, to everyone (`provide_mode always`
and no LAN VPN), is added as a provider, which the account's device limits do
not hold back; turning the LAN VPN on or off later adds it again in its new
role. `urnetwork login` says when the router is on your account, or why
not yet; the daemon keeps trying by itself (for example while the router's
WAN or DNS is not up yet after a boot). The sign-in, the router's client and
its device identity are kept in `/etc/urnetwork` (mode 0700, files 0600).
`urnetwork logout` removes them.

`urnetwork status` (or `/etc/init.d/urnetwork status`) shows whether the
router is on your account and the error when it is not working, and
`urnetwork log` prints the daemon's own log, `/var/log/urnetwork.log` (in
RAM, about 128 KiB at most). `logread` keeps only the most recent lines of
every service on the router, so a busy service can push the daemon's lines
out of it within seconds.

## Settings

What the router does:

```sh
urnetwork mode lan-vpn     # route the LAN through URnetwork
urnetwork mode provider    # share this router's connection
urnetwork mode both
urnetwork mode neither     # the default
urnetwork mode             # the current mode
```

One setting at a time (`urnetwork set help` lists them):

```sh
urnetwork set vpn on|off
urnetwork set provide never|network|always
urnetwork set location de          # or best
urnetwork set kill-switch on|off
urnetwork set ipv6 block|tunnel
urnetwork set auto-update on|off
```

Both write UCI with the router's `uci`, commit, and reload the service, so a
change applies at once. The settings are UCI, `/etc/config/urnetwork`, section
`main`. After a change with `uci` itself, run `uci commit urnetwork` and then
`/etc/init.d/urnetwork reload`: a commit from a shell only writes the file and
does not reload the daemon (LuCI's Save & Apply reloads it). The reload
restarts the daemon when its configuration changed.

| Option | Default | |
|---|---|---|
| `enabled` | `1` | run the daemon |
| `vpn` | `0` | route LAN clients through URnetwork |
| `lan_mode` | `all` | `all` clients on `lan_device`, or only the `selected` ones |
| `lan_device` (list) | `br-lan` | the LAN devices whose clients are routed |
| `client` (list) | | selected clients: IPv4 addresses or networks, or MAC addresses |
| `location` | (best available) | an exit country code, such as `de` |
| `kill_switch` | `0` | keep routed clients off the internet while the tunnel is down |
| `ipv6` | `block` | routed clients' IPv6: `block` or `tunnel` |
| `provide_mode` | `never` | share this connection: `never`, `network` (your own devices) or `always` |
| `auto_update` | `1` | install new versions from the signed feed, daily |
| `state_dir` | `/etc/urnetwork` | sign-in and identity |
| `memory_mb` | `48` | the sdk's memory target |

Route the whole LAN:

```sh
urnetwork set vpn on
```

Route two devices only, one by address and one by MAC (which also covers its
IPv6):

```sh
uci set urnetwork.main.lan_mode=selected
uci add_list urnetwork.main.client=192.168.1.23
uci add_list urnetwork.main.client=aa:bb:cc:dd:ee:ff
uci commit urnetwork
urnetwork set vpn on
```

## How the routing works

- Packets from a routed client get a firewall mark (`0x10000000`) in the
  `inet urnetwork` nft table. Two policy rules send marked packets first to
  the main table for anything more specific than a default route (the LAN
  itself and other local networks), then to table 7300, whose default route
  is the tunnel `urnet0`. Nothing the router sends itself is marked.
- fw4's `urnetwork` zone lets `lan` forward into the tunnel and masquerades
  it.
- DNS: a routed client's queries to the router are redirected into the
  tunnel to the sdk's in-tunnel resolver, which resolves over DNS-over-HTTPS,
  so they do not go out through the router's own resolver. Queries to any
  other server travel through the tunnel like other traffic.
- IPv6: with `ipv6 block` (the default) a routed client's forwarded IPv6 is
  refused, so it can never leave outside the tunnel. `ipv6 tunnel` carries it
  through the tunnel instead (masqueraded). A client selected by IPv4 address
  is routed for IPv4 only; select it by MAC to cover IPv6 too.
- Kill switch: while the daemon runs, routed clients only have the tunnel. With
  `kill_switch 1` the routing also stays in place when the tunnel or the
  daemon stops, with an unreachable default behind the tunnel route, so routed
  clients have no connection rather than a direct one. `urnetwork revert`
  lifts it. With `kill_switch 0` (the default, as in the apps) stopping the
  daemon gives routed clients their direct connection back.

`urnetwork diagnose` prints the configuration, the commands and nft table it
installs, and what the router has now; `urnetwork revert` removes the rules,
table 7300 and the nft table.

## Provider mode

`provide_mode always` shares the router's connection with URnetwork users,
`network` only with your own devices, and `never` (the default, as in the
apps) not at all. Providing uses outbound connections only: nothing is opened
on the WAN, and the router runs no extender (its TCP 443 belongs to LuCI and
its WAN takes no inbound connections).

## Uninstall

```sh
apk del urnetwork        # OpenWrt 25.12 and snapshots
opkg remove urnetwork    # OpenWrt 24.10
```

The service stops, any kill switch routing is lifted, the firewall zone is
removed, and so are the package feed, its key and the daily update.
`/etc/urnetwork` (the sign-in) stays until you delete it.

## Development

```sh
./test.sh                     # what the nightly runs: go vet, go test, and the arm64 release, packed and checked
go test ./...                 # with sibling checkouts of sdk, connect, glog, quic-go, goidenticons, gvisor
tests/openwrt-rootfs.sh       # install, upgrade and removal on OpenWrt 24.10 (opkg), 25.12 and a snapshot (apk), in Docker
tests/openwrt-installer.sh    # install.sh end to end on OpenWrt 24.10 and 25.12, against a test feed signed with throwaway keys
```

`tests/openwrt-installer.sh` serves a feed laid out and signed as the real
one (`tests/make-test-feed.sh`, with throwaway keys) and test copies of
`install.sh` (only its three pin lines differ) from a container, and checks
a fresh install with the prompts on a real terminal (`tests/tty-driver.py`),
with flags, and with neither; refusals of an index signed by another key, an
index changed after signing and a package that is not the index's, each
leaving nothing installed; and an update through the package manager.

The nightly ([urnetwork/build](https://github.com/urnetwork/build)
`all/run.sh`) builds and packs every architecture with
`scripts/build-release.sh`, checks the files with `scripts/check-packages.py`
and attaches them to its release in one archive,
`urnetwork-openwrt-<version>-packages.tar.gz`. The URnetwork release program
(a manual run) publishes this repository's release from it: the `.ipk`
files, the `.apk` files and the feed source archives in an archive each, with
`SHA256SUMS` of the archives and every file in them, signed; then the package
feed.

```sh
VERSION=<yyyy.m.d>-<code> OUT_DIR=out scripts/build-release.sh            # every GOARCH below
VERSION=<yyyy.m.d>-<code> OUT_DIR=out scripts/build-release.sh mipsle     # some of them
```

For each GOARCH it builds the static binary (`CGO_ENABLED=0`, `-trimpath`,
`-X main.Version=<version>`), then `scripts/make-ipk.sh` writes
`urnetwork-openwrt-<version>-linux-<goarch>.tar.gz` (the binary, LICENSE and
NOTICE, which the feed package downloads in the release's feed-sources
archive) and the `.ipk` files, and
`scripts/make-apk.sh` writes the `.apk` files (APK v3, version
`<yyyy.m.d>-r<code>`, made by `apk mkpkg` in a pinned Alpine container, so it
needs Docker). Both pack the same files and scripts as the feed package, one
package per OpenWrt package architecture (`scripts/openwrt-arches.sh`;
`OPENWRT_ARCHES` overrides them):

| GOARCH | OpenWrt package architectures |
|---|---|
| `arm64` | `aarch64_cortex-a53`, `aarch64_cortex-a72`, `aarch64_cortex-a76`, `aarch64_generic` |
| `arm` (GOARM=7) | `arm_cortex-a5_vfpv4`, `arm_cortex-a7`, `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a7_vfpv4`, `arm_cortex-a8_vfpv3`, `arm_cortex-a9_neon`, `arm_cortex-a9_vfpv3-d16`, `arm_cortex-a15_neon-vfpv4` |
| `amd64` | `x86_64` |
| `386` | `i386_pentium4` |
| `mipsle` (softfloat) | `mipsel_24kc`, `mipsel_24kc_24kf`, `mipsel_74kc`, `mipsel_mips32` |
| `mips` (softfloat) | `mips_24kc`, `mips_4kec`, `mips_mips32` |
| `mips64le` (softfloat) | `mips64el_mips64r2` |
| `mips64` (softfloat) | `mips64_mips64r2`, `mips64_octeonplus` |

## License

[MPL-2.0](LICENSE).
