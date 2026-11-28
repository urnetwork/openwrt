// Command urnetwork is URnetwork for OpenWrt: `urnetwork daemon` (run by
// procd from /etc/init.d/urnetwork) routes the LAN through URnetwork and
// provides, and the other commands sign the router in and report on it.
package main

import (
	"os"

	"github.com/urnetwork/openwrt/router"
)

// Version is stamped by the build (-ldflags "-X main.Version=...").
var Version string

func main() {
	os.Exit(router.Main(os.Args[1:], Version))
}
