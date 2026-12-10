# SPDX-License-Identifier: MPL-2.0
#
# The CPU families the release builds, and the OpenWrt package architectures
# each one's static Go binary runs on. Sourced (POSIX sh) by make-ipk.sh,
# make-apk.sh, build-release.sh, check-packages.sh and update-feed.sh.
#
# opkg and apk install a package only on an architecture the router lists
# (`opkg print-architecture`, or /etc/apk/arch on OpenWrt 25.12 and later), so
# every architecture gets its own package. The lists follow the package
# directories of OpenWrt 24.10, 25.12 and snapshots:
#   arm64      every aarch64 architecture
#   arm        GOARM=7: the ARMv7 architectures with VFPv3 or later. Not
#              arm_cortex-a9 (bcm53xx, which has no FPU: Go's runtime refuses to
#              start there), and not the ARMv5 and ARMv6 architectures.
#   amd64      x86_64
#   386        i386_pentium4 (Go's 386 port needs SSE2, so not pentium-mmx)
#   mipsle, mips, mips64le, mips64
#              softfloat (GOMIPS, GOMIPS64), which runs with or without an FPU

# shellcheck disable=SC2034 # the scripts that source this read it
OPENWRT_GOARCHES="arm64 arm amd64 386 mipsle mips mips64le mips64"

# openwrt_arches <goarch>: the package architectures, space-separated
openwrt_arches() {
  case "$1" in
    arm64) echo "aarch64_cortex-a53 aarch64_cortex-a72 aarch64_cortex-a76 aarch64_generic" ;;
    arm) echo "arm_cortex-a5_vfpv4 arm_cortex-a7 arm_cortex-a7_neon-vfpv4 arm_cortex-a7_vfpv4 arm_cortex-a8_vfpv3 arm_cortex-a9_neon arm_cortex-a9_vfpv3-d16 arm_cortex-a15_neon-vfpv4" ;;
    amd64) echo "x86_64" ;;
    386) echo "i386_pentium4" ;;
    mipsle) echo "mipsel_24kc mipsel_24kc_24kf mipsel_74kc mipsel_mips32" ;;
    mips) echo "mips_24kc mips_4kec mips_mips32" ;;
    mips64le) echo "mips64el_mips64r2" ;;
    mips64) echo "mips64_mips64r2 mips64_octeonplus" ;;
    *) return 1 ;;
  esac
}

# openwrt_goenv <goarch>: the extra Go environment for that family, as
# NAME=value words for env(1)
openwrt_goenv() {
  case "$1" in
    arm) echo "GOARM=7" ;;
    mips|mipsle) echo "GOMIPS=softfloat" ;;
    mips64|mips64le) echo "GOMIPS64=softfloat" ;;
  esac
}
