package router

import (
	"strings"
	"testing"
)

const fullConfig = `
# URnetwork
config urnetwork 'main'
	option vpn '1'
	option lan_mode "selected"
	list lan_device 'br-lan'
	list lan_device 'br-guest'
	list client '192.0.2.23'
	list client '198.51.100.0/28'
	list client 'AA:BB:CC:DD:EE:01'   # a phone, by MAC
	option location 'DE'
	option kill_switch 'on'
	option ipv6 'tunnel'
	option provide_mode 'network'
	option state_dir '/srv/urnetwork'
	option memory_mb '64'
`

func TestParseConfigReadsEveryOption(t *testing.T) {
	c, err := ParseConfig(strings.NewReader(fullConfig))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Vpn || c.LanMode != LanModeSelected || strings.Join(c.LanDevices, ",") != "br-lan,br-guest" ||
		c.Location != "de" || !c.KillSwitch || c.Ipv6 != Ipv6Tunnel || c.ProvideMode != ProvideNetwork ||
		c.StateDir != "/srv/urnetwork" || c.MemoryMb != 64 || c.TunDevice != "urnet0" {
		t.Fatalf("%+v", c)
	}
	if len(c.ClientNets) != 2 || c.ClientNets[0].String() != "192.0.2.23/32" || c.ClientNets[1].String() != "198.51.100.0/28" {
		t.Fatalf("client nets %v", c.ClientNets)
	}
	if len(c.ClientMacs) != 1 || c.ClientMacs[0] != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("client macs %v", c.ClientMacs)
	}
}

// An empty or missing configuration routes nothing and provides nothing:
// the apps' defaults (provide never; the kill switch off, owner 2026-10-02).
func TestDefaultConfig(t *testing.T) {
	c, err := ParseConfig(strings.NewReader("config urnetwork 'main'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Vpn || c.KillSwitch || c.ProvideMode != ProvideNever || c.LanMode != LanModeAll || c.Ipv6 != Ipv6Block ||
		strings.Join(c.LanDevices, ",") != "br-lan" || c.StateDir != "/etc/urnetwork" {
		t.Fatalf("%+v", c)
	}
	if c, err := LoadConfig("/nonexistent/urnetwork"); err != nil || c.Vpn {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestParseConfigRefusesBadValues(t *testing.T) {
	for _, body := range []string{
		"option lan_mode 'some'",
		"option vpn 'maybe'",
		"list client 'not-an-address'",
		"list client '2001:db8::1'",
		"option location 'germany'",
		"option ipv6 'leak'",
		"option provide_mode 'auto'",
		"option state_dir 'relative/dir'",
		"option memory_mb '2'",
		"list lan_device 'br lan'",
		"list lan_device 'a-device-name-too-long'",
		"option vpn '1'\n\toption lan_mode 'selected'",
		"option location 'de",
	} {
		if _, err := ParseConfig(strings.NewReader("config urnetwork 'main'\n\t" + body + "\n")); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
	if _, err := ParseConfig(strings.NewReader("option vpn '1'\n")); err == nil {
		t.Error("an option outside a section was accepted")
	}
}

func TestUciWords(t *testing.T) {
	for _, c := range []struct {
		line string
		want string
	}{
		{`option a 'b c'`, "option|a|b c"},
		{`option a "b \"c\""`, `option|a|b "c"`},
		{`option a b # comment`, "option|a|b"},
		{`option a 'b#c'`, "option|a|b#c"},
		{`  # only a comment`, ""},
	} {
		words, err := uciWords(c.line)
		if err != nil || strings.Join(words, "|") != c.want {
			t.Errorf("%q: %q %v, want %q", c.line, strings.Join(words, "|"), err, c.want)
		}
	}
}
