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

Every nightly release in
[urnetwork/build](https://github.com/urnetwork/build/releases) carries the
packages, one per OpenWrt package architecture: `urnetwork_<version>_<arch>.apk`
for OpenWrt 25.12 and the snapshots, whose package manager is apk, and
`urnetwork_<version>_<arch>.ipk` for OpenWrt 24.10 (opkg). The release's
signed `BUILDER-SHA256SUMS` lists their sha256.

On OpenWrt 25.12 or a snapshot, `cat /etc/apk/arch` shows the router's
architecture (for example `aarch64_generic`). Download that package to the
router, or copy it there from a computer (`scp -O <file> root@<router>:/tmp/`),
and install it. The packages are not signed with an OpenWrt key, so apk needs
`--allow-untrusted`; `sha256sum` of the file should match its line in the
release's `BUILDER-SHA256SUMS`.

```sh
wget -O /tmp/urnetwork.apk https://github.com/urnetwork/build/releases/download/v<version>/urnetwork_<version>_<arch>.apk
sha256sum /tmp/urnetwork.apk
apk update
apk add --allow-untrusted /tmp/urnetwork.apk
```

On OpenWrt 24.10, `opkg print-architecture` shows the architecture:

```sh
opkg update
opkg install ./urnetwork_<version>_<arch>.ipk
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
family, by the sha256 in `package/urnetwork/version.mk`; it does not compile
it. The URnetwork sdk needs Go 1.27.4 and builds from sibling checkouts of its
modules (the replace directives in `go.mod`), which the OpenWrt toolchain does
not provide. `scripts/update-feed.sh <version>` points the feed at a
published release.

## Sign in

Get an auth code from your URnetwork app or your account page on
[ur.io](https://ur.io), then on the router:

```sh
urnetwork login <auth code>
urnetwork status
```

The sign-in and the router's device identity are kept in `/etc/urnetwork`
(mode 0700, files 0600). `urnetwork logout` removes them.

## Settings

UCI, `/etc/config/urnetwork`, section `main`; after a change run
`uci commit urnetwork` (LuCI's Save & Apply does it), which restarts the
daemon.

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
| `state_dir` | `/etc/urnetwork` | sign-in and identity |
| `memory_mb` | `48` | the sdk's memory target |

Route the whole LAN:

```sh
uci set urnetwork.main.vpn=1
uci commit urnetwork
```

Route two devices only, one by address and one by MAC (which also covers its
IPv6):

```sh
uci set urnetwork.main.vpn=1
uci set urnetwork.main.lan_mode=selected
uci add_list urnetwork.main.client=192.168.1.23
uci add_list urnetwork.main.client=aa:bb:cc:dd:ee:ff
uci commit urnetwork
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

The service stops, any kill switch routing is lifted and the firewall zone
is removed. `/etc/urnetwork` (the sign-in) stays until you delete it.

## Development

```sh
./test.sh                     # what the nightly runs: go vet, go test, and the arm64 release, packed and checked
go test ./...                 # with sibling checkouts of sdk, connect, glog, quic-go, goidenticons, gvisor
tests/openwrt-rootfs.sh       # install, upgrade and removal on OpenWrt 24.10 (opkg), 25.12 and a snapshot (apk), in Docker
```

The nightly ([urnetwork/build](https://github.com/urnetwork/build)
`all/run.sh`) builds and packs every architecture with
`scripts/build-release.sh`, checks the files with `scripts/check-packages.py`
and attaches them to its release:

```sh
VERSION=<yyyy.m.d>-<code> OUT_DIR=out scripts/build-release.sh            # every GOARCH below
VERSION=<yyyy.m.d>-<code> OUT_DIR=out scripts/build-release.sh mipsle     # some of them
```

For each GOARCH it builds the static binary (`CGO_ENABLED=0`, `-trimpath`,
`-X main.Version=<version>`), then `scripts/make-ipk.sh` writes
`urnetwork-openwrt-<version>-linux-<goarch>.tar.gz` (the binary, LICENSE and
NOTICE, which the feed downloads) and the `.ipk` files, and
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
