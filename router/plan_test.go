package router

import (
	"net"
	"strings"
	"testing"
)

var testFacts = TunnelFacts{Device: "urnet0", Address4: "169.254.20.1", Address6: "fd00:db8:1::2", Prefix6: 64, Dns4: "169.254.53.53", Dns6: "2001:db8:53::53"}

func joined(cmds [][]string) string {
	lines := make([]string, len(cmds))
	for i, c := range cmds {
		lines[i] = strings.Join(c, " ")
	}
	return strings.Join(lines, "\n")
}

// All LAN clients, IPv4 only: one route, two rules, nothing for IPv6.
func TestRoutingCommandsAllLan(t *testing.T) {
	c := DefaultConfig()
	c.Vpn = true
	got := joined(RoutingCommands(c, testFacts))
	want := "ip -4 route replace default dev urnet0 table 7300\n" +
		"ip -4 rule add fwmark 0x10000000/0x10000000 lookup main suppress_prefixlength 0 priority 7290\n" +
		"ip -4 rule add fwmark 0x10000000/0x10000000 lookup 7300 priority 7300"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	tunnel := joined(TunnelCommands(c, testFacts))
	if tunnel != "ip link set dev urnet0 mtu 1280\nip -4 addr replace 169.254.20.1/32 dev urnet0\nip link set dev urnet0 up" {
		t.Fatalf("tunnel commands\n%s", tunnel)
	}
}

// The kill switch adds an unreachable default behind the tunnel route;
// IPv6 through the tunnel repeats everything for -6.
func TestRoutingCommandsKillSwitchAndIpv6(t *testing.T) {
	c := DefaultConfig()
	c.Vpn, c.KillSwitch, c.Ipv6 = true, true, Ipv6Tunnel
	got := joined(RoutingCommands(c, testFacts))
	for _, want := range []string{
		"ip -4 route replace unreachable default metric 4278198272 table 7300",
		"ip -6 route replace default dev urnet0 table 7300",
		"ip -6 route replace unreachable default metric 4278198272 table 7300",
		"ip -6 rule add fwmark 0x10000000/0x10000000 lookup 7300 priority 7300",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if !strings.Contains(joined(TunnelCommands(c, testFacts)), "ip -6 addr replace fd00:db8:1::2/64 dev urnet0 nodad") {
		t.Fatal("no IPv6 address on the tunnel")
	}
}

func TestClearCommandsCoverBothFamiliesAndTheTable(t *testing.T) {
	got := joined(ClearCommands())
	for _, want := range []string{"ip -4 rule del priority 7290", "ip -6 rule del priority 7300", "ip -4 route flush table 7300", "ip -6 route flush table 7300", "nft delete table inet urnetwork"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

// All LAN: every packet from a LAN device is marked; routed DNS to the router
// goes to the in-tunnel resolver; routed IPv6 is refused.
func TestNftRulesetAllLan(t *testing.T) {
	c := DefaultConfig()
	c.Vpn = true
	got := NftRuleset(c, testFacts)
	for _, want := range []string{
		"table inet urnetwork\ndelete table inet urnetwork\ntable inet urnetwork {\n",
		"\t\telements = { \"br-lan\" }\n",
		"\t\tiifname @lan_devices meta mark set meta mark | 0x10000000\n",
		"\t\tmeta nfproto ipv4 iifname @lan_devices meta mark & 0x10000000 == 0x10000000 fib daddr type local udp dport 53 dnat ip to 169.254.53.53\n",
		"\t\tmeta nfproto ipv4 iifname @lan_devices meta mark & 0x10000000 == 0x10000000 fib daddr type local tcp dport 53 dnat ip to 169.254.53.53\n",
		"\t\tmeta nfproto ipv6 iifname @lan_devices meta mark & 0x10000000 == 0x10000000 oifname != @lan_devices reject with icmpv6 admin-prohibited\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "dnat ip6") || strings.Contains(got, "clients4") {
		t.Fatalf("all-LAN IPv4 ruleset:\n%s", got)
	}
}

// Selected clients: only their packets are marked, by IPv4 source or MAC.
func TestNftRulesetSelectedClients(t *testing.T) {
	c := DefaultConfig()
	c.Vpn, c.LanMode, c.Ipv6 = true, LanModeSelected, Ipv6Tunnel
	_, n, _ := net.ParseCIDR("192.0.2.23/32")
	c.ClientNets = []*net.IPNet{n}
	c.ClientMacs = []string{"aa:bb:cc:dd:ee:01"}
	got := NftRuleset(c, testFacts)
	for _, want := range []string{
		"\tset clients4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t\telements = { 192.0.2.23/32 }\n\t}\n",
		"\tset client_macs {\n\t\ttype ether_addr\n\t\telements = { aa:bb:cc:dd:ee:01 }\n\t}\n",
		"\t\tiifname @lan_devices ip saddr @clients4 meta mark set meta mark | 0x10000000\n",
		"\t\tiifname @lan_devices ether saddr @client_macs meta mark set meta mark | 0x10000000\n",
		"udp dport 53 dnat ip6 to 2001:db8:53::53\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "\t\tiifname @lan_devices meta mark set") || strings.Contains(got, "reject") {
		t.Fatalf("selected clients must not mark every LAN packet or refuse IPv6 they tunnel:\n%s", got)
	}
}
