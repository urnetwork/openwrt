// Package router runs URnetwork on an OpenWrt router: the urnetworkd daemon
// (VPN for the LAN and provider mode, through the URnetwork sdk) and the
// urnetwork command that talks to it. It follows the linux urnetworkd: one
// privileged daemon owns the tunnel and the device, and a newline-JSON
// control socket serves the command line. Unlike a desktop, the router's own
// traffic never enters the tunnel; only LAN clients are routed into it.
package router

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

// Lan modes: route every LAN client, or the listed clients only.
const (
	LanModeAll      = "all"
	LanModeSelected = "selected"
)

// Ipv6 policies for routed clients: refuse their IPv6 so it can never leave
// outside the tunnel (the default), or carry it through the tunnel.
const (
	Ipv6Block  = "block"
	Ipv6Tunnel = "tunnel"
)

// Provide modes (the sdk's provide control modes a router can use).
const (
	ProvideNever   = "never"
	ProvideNetwork = "network"
	ProvideAlways  = "always"
)

// Config is /etc/config/urnetwork, section `urnetwork 'main'`.
type Config struct {
	// Vpn routes LAN traffic through URnetwork.
	Vpn bool
	// LanMode is LanModeAll or LanModeSelected.
	LanMode string
	// LanDevices are the LAN devices whose clients are routed (br-lan).
	LanDevices []string
	// Clients are the selected clients: IPv4 addresses or networks, and MAC
	// addresses (which select IPv6 too).
	ClientNets []*net.IPNet
	ClientMacs []string
	// Location is empty for the best available exit, or a country code.
	Location string
	// KillSwitch keeps routed clients off the internet while the tunnel is
	// down, including when the daemon is stopped.
	KillSwitch bool
	// Ipv6 is Ipv6Block or Ipv6Tunnel.
	Ipv6 string
	// ProvideMode shares this router's connection on the network: never (the
	// apps' default), network (only this account's own devices) or always.
	ProvideMode string
	// AutoUpdate lets the daily job (`urnetwork update --auto`, from cron)
	// upgrade the package from the signed URnetwork feed.
	AutoUpdate bool
	// StateDir keeps the sign-in and the device identity.
	StateDir string
	// MemoryMb is the sdk's memory target, in MiB.
	MemoryMb int
	// TunDevice is the tunnel device's name.
	TunDevice string
}

// DefaultConfig is the configuration with no options set.
func DefaultConfig() *Config {
	return &Config{
		Vpn:         false,
		LanMode:     LanModeAll,
		LanDevices:  []string{"br-lan"},
		KillSwitch:  false,
		Ipv6:        Ipv6Block,
		ProvideMode: ProvideNever,
		AutoUpdate:  true,
		StateDir:    "/etc/urnetwork",
		MemoryMb:    48,
		TunDevice:   "urnet0",
	}
}

// uciSection is one `config <type> '<name>'` section.
type uciSection struct {
	typ, name string
	options   map[string]string
	lists     map[string][]string
}

// parseUci reads the UCI file format: config, option and list lines, with
// single or double quotes, and # comments.
func parseUci(r io.Reader) ([]*uciSection, error) {
	var sections []*uciSection
	var current *uciSection
	scanner := bufio.NewScanner(r)
	n := 0
	for scanner.Scan() {
		n++
		words, err := uciWords(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "config":
			if len(words) < 2 || len(words) > 3 {
				return nil, fmt.Errorf("line %d: config needs a type and an optional name", n)
			}
			current = &uciSection{typ: words[1], options: map[string]string{}, lists: map[string][]string{}}
			if len(words) == 3 {
				current.name = words[2]
			}
			sections = append(sections, current)
		case "option", "list":
			if current == nil {
				return nil, fmt.Errorf("line %d: %s outside a section", n, words[0])
			}
			if len(words) != 3 {
				return nil, fmt.Errorf("line %d: %s needs a name and a value", n, words[0])
			}
			if words[0] == "option" {
				current.options[words[1]] = words[2]
			} else {
				current.lists[words[1]] = append(current.lists[words[1]], words[2])
			}
		default:
			return nil, fmt.Errorf("line %d: unknown keyword %q", n, words[0])
		}
	}
	return sections, scanner.Err()
}

// uciWords splits one line into words, honoring quotes and comments.
func uciWords(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	quote := byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(line) {
				i++
				word.WriteByte(line[i])
			} else {
				word.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			inWord = true
		case c == '#':
			if !inWord {
				i = len(line)
				continue
			}
			word.WriteByte(c)
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}

// LoadConfig reads the configuration file; a missing file is the defaults.
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseConfig(f)
}

// ParseConfig reads the `urnetwork` section named main (or the first one).
func ParseConfig(r io.Reader) (*Config, error) {
	sections, err := parseUci(r)
	if err != nil {
		return nil, err
	}
	c := DefaultConfig()
	var s *uciSection
	for _, section := range sections {
		if section.typ == "urnetwork" && (s == nil || section.name == "main") {
			s = section
		}
	}
	if s == nil {
		return c, nil
	}
	boolOption := func(name string, value *bool) error {
		v, ok := s.options[name]
		if !ok {
			return nil
		}
		switch v {
		case "1", "on", "true", "yes", "enabled":
			*value = true
		case "0", "off", "false", "no", "disabled":
			*value = false
		default:
			return fmt.Errorf("option %s: %q is not a boolean", name, v)
		}
		return nil
	}
	if err := boolOption("vpn", &c.Vpn); err != nil {
		return nil, err
	}
	if err := boolOption("kill_switch", &c.KillSwitch); err != nil {
		return nil, err
	}
	if err := boolOption("auto_update", &c.AutoUpdate); err != nil {
		return nil, err
	}
	if v, ok := s.options["lan_mode"]; ok {
		if v != LanModeAll && v != LanModeSelected {
			return nil, fmt.Errorf("option lan_mode: %q is not all or selected", v)
		}
		c.LanMode = v
	}
	if devices := s.lists["lan_device"]; len(devices) > 0 {
		c.LanDevices = nil
		for _, d := range devices {
			if !validDeviceName(d) {
				return nil, fmt.Errorf("list lan_device: %q is not a device name", d)
			}
			c.LanDevices = append(c.LanDevices, d)
		}
	}
	for _, client := range s.lists["client"] {
		if mac, err := net.ParseMAC(client); err == nil && len(mac) == 6 {
			c.ClientMacs = append(c.ClientMacs, mac.String())
			continue
		}
		text := client
		if !strings.Contains(text, "/") {
			text += "/32"
		}
		ip, ipNet, err := net.ParseCIDR(text)
		if err != nil || ip.To4() == nil {
			return nil, fmt.Errorf("list client: %q is not an IPv4 address, IPv4 network or MAC address", client)
		}
		c.ClientNets = append(c.ClientNets, ipNet)
	}
	if v, ok := s.options["location"]; ok {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" && (len(v) != 2 || v[0] < 'a' || v[0] > 'z' || v[1] < 'a' || v[1] > 'z') {
			return nil, fmt.Errorf("option location: %q is not empty or a two-letter country code", v)
		}
		c.Location = v
	}
	if v, ok := s.options["ipv6"]; ok {
		if v != Ipv6Block && v != Ipv6Tunnel {
			return nil, fmt.Errorf("option ipv6: %q is not block or tunnel", v)
		}
		c.Ipv6 = v
	}
	if v, ok := s.options["provide_mode"]; ok {
		if v != ProvideNever && v != ProvideNetwork && v != ProvideAlways {
			return nil, fmt.Errorf("option provide_mode: %q is not never, network or always", v)
		}
		c.ProvideMode = v
	}
	if v, ok := s.options["state_dir"]; ok {
		if !strings.HasPrefix(v, "/") {
			return nil, fmt.Errorf("option state_dir: %q is not an absolute path", v)
		}
		c.StateDir = v
	}
	if v, ok := s.options["memory_mb"]; ok {
		mb, err := strconv.Atoi(v)
		if err != nil || mb < 16 || mb > 4096 {
			return nil, fmt.Errorf("option memory_mb: %q is not a size from 16 to 4096", v)
		}
		c.MemoryMb = mb
	}
	if c.Vpn && c.LanMode == LanModeSelected && len(c.ClientNets) == 0 && len(c.ClientMacs) == 0 {
		return nil, fmt.Errorf("lan_mode selected needs at least one list client")
	}
	return c, nil
}

// validDeviceName accepts Linux interface names (at most 15 characters, no
// slash or space), which also keeps them safe inside nft strings.
func validDeviceName(name string) bool {
	if name == "" || len(name) > 15 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '@') {
			return false
		}
	}
	return true
}
