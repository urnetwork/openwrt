# Written by scripts/update-feed.sh <version>-<code> from a published
# urnetwork/openwrt release; until the first release there is nothing to fetch.
PKG_VERSION:=0.0.0
PKG_RELEASE:=0

# sha256 of urnetwork-openwrt-<version>-<code>-feed-sources.tar, the archive
# the release carries the feed source archives in
URNETWORK_SOURCES_HASH:=

# sha256 of urnetwork-openwrt-<version>-<code>-linux-<goarch>.tar.gz
URNETWORK_HASH_arm64:=
URNETWORK_HASH_arm:=
URNETWORK_HASH_amd64:=
URNETWORK_HASH_386:=
URNETWORK_HASH_mipsle:=
URNETWORK_HASH_mips:=
URNETWORK_HASH_mips64le:=
URNETWORK_HASH_mips64:=
