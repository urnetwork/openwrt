# SPDX-License-Identifier: MPL-2.0
#
# URnetwork for OpenWrt, as a package for the OpenWrt SDK or a feed:
#
#   echo "src-git urnetwork https://github.com/urnetwork/openwrt.git" >> feeds.conf
#   ./scripts/feeds update urnetwork && ./scripts/feeds install urnetwork
#   make package/urnetwork/compile
#
# The binary is the official prebuilt one from the urnetwork/openwrt release
# for the target's CPU family: the release's urnetwork-openwrt-<version>-
# feed-sources.tar (the feed source archives of every CPU family, in one
# archive: a release carries a few archives, not a file per architecture) is
# downloaded and checked against its sha256 in version.mk, and the family's
# urnetwork-openwrt-<version>-linux-<goarch>.tar.gz is taken from it and
# checked against its own sha256 there before it is unpacked. It is not
# compiled here: the URnetwork sdk needs Go 1.27.4 and builds from sibling
# checkouts of its modules (see README.md), neither of which the OpenWrt
# toolchain provides. scripts/update-feed.sh <version> sets the version and the
# hashes from a published release.

include $(TOPDIR)/rules.mk

PKG_NAME:=urnetwork
include ./version.mk

PKG_LICENSE:=MPL-2.0
PKG_LICENSE_FILES:=LICENSE NOTICE
PKG_MAINTAINER:=URnetwork <support@ur.io>

URNETWORK_GOARCH:=$(strip \
	$(if $(filter aarch64,$(ARCH)),arm64, \
	$(if $(filter arm,$(ARCH)),arm, \
	$(if $(filter x86_64,$(ARCH)),amd64, \
	$(if $(filter i386,$(ARCH)),386, \
	$(if $(filter mipsel,$(ARCH)),mipsle, \
	$(if $(filter mips,$(ARCH)),mips, \
	$(if $(filter mips64el,$(ARCH)),mips64le, \
	$(if $(filter mips64,$(ARCH)),mips64)))))))))

URNETWORK_VC:=$(PKG_VERSION)-$(PKG_RELEASE)
URNETWORK_TARBALL:=urnetwork-openwrt-$(URNETWORK_VC)-linux-$(URNETWORK_GOARCH).tar.gz
PKG_SOURCE:=urnetwork-openwrt-$(URNETWORK_VC)-feed-sources.tar
PKG_SOURCE_URL:=https://github.com/urnetwork/openwrt/releases/download/v$(URNETWORK_VC)/
PKG_HASH:=$(URNETWORK_SOURCES_HASH)
PKG_BUILD_DIR:=$(BUILD_DIR)/urnetwork-openwrt-$(URNETWORK_VC)-$(URNETWORK_GOARCH)

include $(INCLUDE_DIR)/package.mk

define Package/urnetwork
  SECTION:=net
  CATEGORY:=Network
  SUBMENU:=VPN
  TITLE:=URnetwork: a decentralized VPN for the LAN, and provider mode
  URL:=https://ur.io
  DEPENDS:=@(aarch64||arm||i386||mips||mipsel||mips64||mips64el||x86_64) +kmod-tun +ip-full +ca-bundle +firewall4
endef

define Package/urnetwork/description
  Routes all LAN clients, or the ones you choose, through URnetwork, a
  decentralized VPN, and can share the router's connection with the network
  (provider mode). The router's own traffic stays outside the tunnel.
  Needs about 50 MB of storage and 128 MB of RAM.
endef

define Package/urnetwork/conffiles
/etc/config/urnetwork
endef

define Build/Prepare
	$(if $(URNETWORK_GOARCH),,$(error urnetwork has no build for ARCH=$(ARCH)))
	$(if $(PKG_HASH),,$(error no sha256 of the feed sources in version.mk: run scripts/update-feed.sh <version>))
	$(if $(URNETWORK_HASH_$(URNETWORK_GOARCH)),,$(error no sha256 for $(URNETWORK_GOARCH) in version.mk: run scripts/update-feed.sh <version>))
	mkdir -p $(PKG_BUILD_DIR)
	$(TAR) -xf $(DL_DIR)/$(PKG_SOURCE) -C $(PKG_BUILD_DIR) $(URNETWORK_TARBALL)
	[ "$$$$($(MKHASH) sha256 $(PKG_BUILD_DIR)/$(URNETWORK_TARBALL))" = "$(URNETWORK_HASH_$(URNETWORK_GOARCH))" ] || { echo "urnetwork: $(URNETWORK_TARBALL) does not match its sha256 in version.mk" >&2; exit 1; }
	$(TAR) -xzf $(PKG_BUILD_DIR)/$(URNETWORK_TARBALL) -C $(PKG_BUILD_DIR)
endef

define Build/Compile
endef

define Package/urnetwork/install
	$(INSTALL_DIR) $(1)/usr/bin $(1)/etc/init.d $(1)/etc/config $(1)/etc/uci-defaults $(1)/lib/upgrade/keep.d
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/urnetwork $(1)/usr/bin/urnetwork
	$(INSTALL_BIN) ./files/urnetwork.init $(1)/etc/init.d/urnetwork
	$(INSTALL_CONF) ./files/urnetwork.config $(1)/etc/config/urnetwork
	$(INSTALL_BIN) ./files/urnetwork.uci-defaults $(1)/etc/uci-defaults/90-urnetwork
	# sysupgrade keeps the sign-in and identity
	$(INSTALL_DATA) ./files/urnetwork.keep $(1)/lib/upgrade/keep.d/urnetwork
endef

# With the default steps (the uci-defaults zone, enabling and starting the
# service): reload fw4 so the zone applies at once on a running router; add
# the signed URnetwork package feed, its key and the daily update job
# (urnetwork feed setup: the feed only when this build names its keys, the job
# always; nothing changes when nothing differs). On an upgrade, restart a
# daemon that is still running so it runs the new binary: apk runs no script
# of the package it replaces, so nothing stopped it, and procd leaves an
# unchanged instance running.
define Package/urnetwork/postinst
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
/etc/init.d/firewall reload >/dev/null 2>&1
/usr/bin/urnetwork feed setup >/dev/null 2>&1
[ "$${PKG_UPGRADE}" = "1" ] && /etc/init.d/urnetwork running >/dev/null 2>&1 && /etc/init.d/urnetwork restart >/dev/null 2>&1
exit 0
endef

# On removal (opkg and apk run no prerm of the package an upgrade replaces):
# lift any kill switch routing, take away the feed, its key and the daily
# update job, and remove the zone.
define Package/urnetwork/prerm
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] && exit 0
/usr/bin/urnetwork revert >/dev/null 2>&1
/usr/bin/urnetwork feed remove >/dev/null 2>&1
uci -q delete firewall.urnetwork
uci -q delete firewall.urnetwork_lan
uci -q commit firewall
/etc/init.d/firewall reload >/dev/null 2>&1
exit 0
endef

$(eval $(call BuildPackage,urnetwork))
