//go:build linux

package router

import (
	"net"
	"os"
	"strings"
	"testing"
)

// The plan against a real kernel and the router's own ip and nft, inside an
// OpenWrt rootfs (tests/openwrt-rootfs.sh runs it with NET_ADMIN and
// /dev/net/tun). It needs root and a disposable network namespace, so it runs
// only when URNETWORK_OPENWRT_INTEGRATION=1.
func TestOpenWrtAppliesAndClearsTheRouting(t *testing.T) {
	if os.Getenv("URNETWORK_OPENWRT_INTEGRATION") != "1" {
		t.Skip("set URNETWORK_OPENWRT_INTEGRATION=1 inside a disposable OpenWrt container")
	}
	r := ExecRunner{}
	fd, err := OpenTun("urnet0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = r.Run("ip", []string{"link", "del", "urnet0"}, "")
		_ = closeFd(fd)
	}()
	facts := TunnelFacts{Device: "urnet0", Address4: "169.254.20.1", Address6: "fd00:db8:1::2", Prefix6: 64, Dns4: "169.254.53.53", Dns6: "2001:db8:53::53"}
	_, clients, _ := net.ParseCIDR("192.0.2.23/32")
	for _, c := range []*Config{
		{Vpn: true, LanMode: LanModeAll, LanDevices: []string{"lo"}, Ipv6: Ipv6Block, TunDevice: "urnet0"},
		{Vpn: true, LanMode: LanModeSelected, LanDevices: []string{"lo"}, ClientNets: []*net.IPNet{clients}, ClientMacs: []string{"aa:bb:cc:dd:ee:01"},
			Ipv6: Ipv6Tunnel, KillSwitch: true, TunDevice: "urnet0"},
	} {
		if err := runAll(r, TunnelCommands(c, facts)); err != nil {
			t.Fatal(err)
		}
		// twice: a re-apply leaves one copy of each rule
		for i := 0; i < 2; i++ {
			if err := ApplyRouting(r, c, facts); err != nil {
				t.Fatalf("%s mode: %v", c.LanMode, err)
			}
		}
		rules, _ := r.Run("ip", []string{"-4", "rule", "show"}, "")
		if strings.Count(rules, "lookup 7300") != 1 || strings.Count(rules, "suppress_prefixlength 0") != 1 {
			t.Fatalf("%s mode rules:\n%s", c.LanMode, rules)
		}
		routes, _ := r.Run("ip", []string{"-4", "route", "show", "table", "7300"}, "")
		if !strings.Contains(routes, "default dev urnet0") || c.KillSwitch != strings.Contains(routes, "unreachable default") {
			t.Fatalf("%s mode routes:\n%s", c.LanMode, routes)
		}
		if c.Ipv6 == Ipv6Tunnel {
			rules6, _ := r.Run("ip", []string{"-6", "rule", "show"}, "")
			if strings.Count(rules6, "lookup 7300") != 1 {
				t.Fatalf("ipv6 rules:\n%s", rules6)
			}
		}
		table, err := r.Run("nft", []string{"list", "table", "inet", "urnetwork"}, "")
		if err != nil || !strings.Contains(table, "chain routed_mark") || !strings.Contains(table, "chain routed_dns") || !strings.Contains(table, "chain routed_forward") {
			t.Fatalf("%s mode nft: %v\n%s", c.LanMode, err, table)
		}
		ClearRouting(r)
		rules, _ = r.Run("ip", []string{"-4", "rule", "show"}, "")
		routes, _ = r.Run("ip", []string{"-4", "route", "show", "table", "7300"}, "")
		if strings.Contains(rules, "7300") || strings.Contains(rules, "suppress_prefixlength") || strings.TrimSpace(routes) != "" {
			t.Fatalf("%s mode left routing behind:\n%s\n%s", c.LanMode, rules, routes)
		}
		if _, err := r.Run("nft", []string{"list", "table", "inet", "urnetwork"}, ""); err == nil {
			t.Fatalf("%s mode left the nft table", c.LanMode)
		}
	}
}
