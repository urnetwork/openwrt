package router

import (
	"fmt"
	"strings"
)

// LAN routing. Packets that arrive from a LAN device and belong to a routed
// client get routeMark in prerouting (table inet urnetwork, chain routed_mark). Two
// policy rules then send marked packets to routeTable, whose default route is
// the tunnel, after a main-table lookup that keeps every route more specific
// than a default (the LAN itself, other local networks) in place. The
// router's own traffic is never marked, so the daemon's connections and the
// router's services never enter the tunnel. Masquerading out of the tunnel
// and the lan->urnetwork forwarding are the fw4 zone that uci-defaults adds.
//
// DNS: a routed client's queries to the router itself are DNATed to the
// sdk's in-tunnel resolver address (its UpgradeMux claims UDP and TCP 53 and
// resolves over DoH), so they leave through the tunnel instead of the
// router's own resolver. Queries to other servers are routed into the tunnel
// like any traffic.
//
// IPv6: Ipv6Block rejects a routed client's forwarded IPv6, so it can never
// leave outside the tunnel; Ipv6Tunnel routes it through the tunnel like
// IPv4. Selecting clients by IPv4 address cannot select their IPv6; a MAC
// address selects both.
//
// The kill switch keeps the rules, the marks and an unreachable default in
// routeTable after the tunnel goes down or the daemon stops, so routed
// clients have no route at all until the tunnel is back or `urnetwork
// revert` removes them.

// These are format facts of the router's netfilter and routing setup, not
// tunables: other packages on the router depend on them staying put.
const (
	routeTable           = 7300
	rulePrioritySuppress = 7290
	rulePriorityTunnel   = 7300
	routeMark            = 0x10000000
	nftTable             = "urnetwork"
	// uint32: the kernel's route metric is 32 bits; an untyped constant
	// overflows int on 32-bit routers
	killSwitchRouteMetric uint32 = 4278198272
	// tunnelMtu is the linux daemon's: the IPv6 minimum MTU
	tunnelMtu = 1280
)

// TunnelFacts are what the sdk device gives the tunnel.
type TunnelFacts struct {
	Device   string
	Address4 string
	Address6 string
	Prefix6  int
	Dns4     string
	Dns6     string
}

func markMask() string { return fmt.Sprintf("0x%x/0x%x", routeMark, routeMark) }

// TunnelCommands configure the tunnel device once the daemon has opened it.
func TunnelCommands(c *Config, t TunnelFacts) [][]string {
	out := [][]string{
		{"ip", "link", "set", "dev", t.Device, "mtu", fmt.Sprint(tunnelMtu)},
		{"ip", "-4", "addr", "replace", t.Address4 + "/32", "dev", t.Device},
	}
	if c.Ipv6 == Ipv6Tunnel && t.Address6 != "" {
		out = append(out, []string{"ip", "-6", "addr", "replace", fmt.Sprintf("%s/%d", t.Address6, t.Prefix6), "dev", t.Device, "nodad"})
	}
	return append(out, []string{"ip", "link", "set", "dev", t.Device, "up"})
}

func families(c *Config) []string {
	if c.Ipv6 == Ipv6Tunnel {
		return []string{"-4", "-6"}
	}
	return []string{"-4"}
}

// RoutingCommands install routeTable and the two policy rules. Clear runs
// first, so applying them twice leaves one copy.
func RoutingCommands(c *Config, t TunnelFacts) [][]string {
	var out [][]string
	for _, f := range families(c) {
		out = append(out, []string{"ip", f, "route", "replace", "default", "dev", t.Device, "table", fmt.Sprint(routeTable)})
		if c.KillSwitch {
			out = append(out, []string{"ip", f, "route", "replace", "unreachable", "default", "metric", fmt.Sprint(killSwitchRouteMetric), "table", fmt.Sprint(routeTable)})
		}
		out = append(out,
			[]string{"ip", f, "rule", "add", "fwmark", markMask(), "lookup", "main", "suppress_prefixlength", "0", "priority", fmt.Sprint(rulePrioritySuppress)},
			[]string{"ip", f, "rule", "add", "fwmark", markMask(), "lookup", fmt.Sprint(routeTable), "priority", fmt.Sprint(rulePriorityTunnel)},
		)
	}
	return out
}

// ClearCommands remove everything routing installed, for both families, so
// a change of the ipv6 option leaves nothing behind. Each may fail when there
// is nothing to remove; rule deletion repeats until none is left.
func ClearCommands() [][]string {
	var out [][]string
	for _, f := range []string{"-4", "-6"} {
		out = append(out,
			[]string{"ip", f, "rule", "del", "priority", fmt.Sprint(rulePrioritySuppress)},
			[]string{"ip", f, "rule", "del", "priority", fmt.Sprint(rulePriorityTunnel)},
			[]string{"ip", f, "route", "flush", "table", fmt.Sprint(routeTable)},
		)
	}
	return append(out, []string{"nft", "delete", "table", "inet", nftTable})
}

// NftRuleset is the urnetwork table, replaced in one transaction by nft -f.
func NftRuleset(c *Config, t TunnelFacts) string {
	var b strings.Builder
	quoted := make([]string, len(c.LanDevices))
	for i, d := range c.LanDevices {
		quoted[i] = `"` + d + `"`
	}
	mark := fmt.Sprintf("0x%x", routeMark)
	fmt.Fprintf(&b, "table inet %s\ndelete table inet %s\ntable inet %s {\n", nftTable, nftTable, nftTable)
	fmt.Fprintf(&b, "\tset lan_devices {\n\t\ttype ifname\n\t\telements = { %s }\n\t}\n", strings.Join(quoted, ", "))
	selectors := []string{""}
	if c.LanMode == LanModeSelected {
		selectors = nil
		if len(c.ClientNets) > 0 {
			nets := make([]string, len(c.ClientNets))
			for i, n := range c.ClientNets {
				nets[i] = n.String()
			}
			fmt.Fprintf(&b, "\tset clients4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t\telements = { %s }\n\t}\n", strings.Join(nets, ", "))
			selectors = append(selectors, "ip saddr @clients4 ")
		}
		if len(c.ClientMacs) > 0 {
			fmt.Fprintf(&b, "\tset client_macs {\n\t\ttype ether_addr\n\t\telements = { %s }\n\t}\n", strings.Join(c.ClientMacs, ", "))
			selectors = append(selectors, "ether saddr @client_macs ")
		}
	}
	b.WriteString("\tchain routed_mark {\n\t\ttype filter hook prerouting priority mangle; policy accept;\n")
	for _, s := range selectors {
		fmt.Fprintf(&b, "\t\tiifname @lan_devices %smeta mark set meta mark | %s\n", s, mark)
	}
	b.WriteString("\t}\n")
	routed := fmt.Sprintf("iifname @lan_devices meta mark & %s == %s", mark, mark)
	b.WriteString("\tchain routed_dns {\n\t\ttype nat hook prerouting priority dstnat - 5; policy accept;\n")
	if t.Dns4 != "" {
		for _, proto := range []string{"udp", "tcp"} {
			fmt.Fprintf(&b, "\t\tmeta nfproto ipv4 %s fib daddr type local %s dport 53 dnat ip to %s\n", routed, proto, t.Dns4)
		}
	}
	if c.Ipv6 == Ipv6Tunnel && t.Dns6 != "" {
		for _, proto := range []string{"udp", "tcp"} {
			fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 %s fib daddr type local %s dport 53 dnat ip6 to %s\n", routed, proto, t.Dns6)
		}
	}
	b.WriteString("\t}\n")
	b.WriteString("\tchain routed_forward {\n\t\ttype filter hook forward priority filter - 5; policy accept;\n")
	if c.Ipv6 == Ipv6Block {
		fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 %s oifname != @lan_devices reject with icmpv6 admin-prohibited\n", routed)
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}
