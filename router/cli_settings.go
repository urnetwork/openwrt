package router

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// `urnetwork set` and `urnetwork mode` change the UCI configuration and
// apply it at once. A change made with uci from a shell takes effect only
// when the service reloads: `uci commit` writes /etc/config/urnetwork and
// nothing more (LuCI's Save & Apply reloads the services it changed), so
// these commands write with the router's own uci, commit, and then reload
// the service (`/etc/init.d/urnetwork reload`: procd restarts the daemon when
// its configuration changed). Without procd (a running daemon outside the
// service) they ask the daemon itself to reload.

// cliSetting is one setting of `urnetwork set`: its UCI option and the
// words it takes, each mapped to the option's value.
type cliSetting struct {
	option string
	values map[string]string
	// usage describes the value; "" lists the words
	usage string
}

var onOffValues = map[string]string{"on": "1", "off": "0"}

var cliSettings = map[string]cliSetting{
	"vpn":         {option: "vpn", values: onOffValues},
	"provide":     {option: "provide_mode", values: map[string]string{ProvideNever: ProvideNever, ProvideNetwork: ProvideNetwork, ProvideAlways: ProvideAlways}},
	"location":    {option: "location", usage: "best|<country code>"},
	"kill-switch": {option: "kill_switch", values: onOffValues},
	"ipv6":        {option: "ipv6", values: map[string]string{Ipv6Block: Ipv6Block, Ipv6Tunnel: Ipv6Tunnel}},
	"auto-update": {option: "auto_update", values: onOffValues},
}

// Modes: what the router does for its LAN and for the network. The installer
// asks for one, with no answer preselected.
const (
	ModeLanVpn   = "lan-vpn"
	ModeProvider = "provider"
	ModeBoth     = "both"
	ModeNeither  = "neither"
)

// modeOptions are each mode's vpn and provide_mode.
var modeOptions = map[string][2]string{
	ModeLanVpn:   {"1", ProvideNever},
	ModeProvider: {"0", ProvideAlways},
	ModeBoth:     {"1", ProvideAlways},
	ModeNeither:  {"0", ProvideNever},
}

// setUsage lists the settings and their values.
func setUsage() string {
	var names []string
	for name := range cliSettings {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		s := cliSettings[name]
		values := s.usage
		if values == "" {
			var words []string
			for word := range s.values {
				words = append(words, word)
			}
			sort.Strings(words)
			values = strings.Join(words, "|")
		}
		fmt.Fprintf(&b, "  urnetwork set %s %s\n", name, values)
	}
	return b.String()
}

// set changes one setting and applies it.
func (self *Cli) set(args []string) int {
	if len(args) != 2 {
		fmt.Fprint(self.Stderr, "usage:\n"+setUsage())
		return exitUsage
	}
	name, word := args[0], strings.ToLower(strings.TrimSpace(args[1]))
	s, ok := cliSettings[name]
	if !ok {
		fmt.Fprintf(self.Stderr, "unknown setting %q; the settings are:\n%s", name, setUsage())
		return exitUsage
	}
	value := ""
	if s.values != nil {
		if value, ok = s.values[word]; !ok {
			fmt.Fprintf(self.Stderr, "%s: %q is not one of: %s", name, word, setUsage())
			return exitUsage
		}
	} else {
		// location: best, or a two-letter country code
		if word != "best" && word != "" {
			if len(word) != 2 || word[0] < 'a' || word[0] > 'z' || word[1] < 'a' || word[1] > 'z' {
				fmt.Fprintf(self.Stderr, "location: %q is not best or a two-letter country code such as de\n", word)
				return exitUsage
			}
			value = word
		}
	}
	if s.option == "vpn" && value == "1" {
		if code := self.checkVpnRoutable(); code != exitOk {
			return code
		}
	}
	return self.apply([][2]string{{s.option, value}})
}

// mode sets the router's mode, or prints it with no argument.
func (self *Cli) mode(args []string) int {
	if len(args) == 0 {
		cfg, err := self.config()
		if err != nil {
			fmt.Fprintln(self.Stderr, err)
			return exitFailed
		}
		fmt.Fprintln(self.Stdout, modeOf(cfg))
		return exitOk
	}
	options, ok := modeOptions[strings.ToLower(args[0])]
	if len(args) != 1 || !ok {
		fmt.Fprintf(self.Stderr, "usage: urnetwork mode %s|%s|%s|%s\n", ModeLanVpn, ModeProvider, ModeBoth, ModeNeither)
		return exitUsage
	}
	if options[0] == "1" {
		if code := self.checkVpnRoutable(); code != exitOk {
			return code
		}
	}
	return self.apply([][2]string{{"vpn", options[0]}, {"provide_mode", options[1]}})
}

// modeOf names a configuration's mode; one with the provide mode network
// (only this account's devices) is none of the four.
func modeOf(cfg *Config) string {
	for _, mode := range []string{ModeLanVpn, ModeProvider, ModeBoth, ModeNeither} {
		options := modeOptions[mode]
		if (options[0] == "1") == cfg.Vpn && options[1] == cfg.ProvideMode {
			return mode
		}
	}
	return fmt.Sprintf("custom: vpn %s, provide %s", onOff(cfg.Vpn), cfg.ProvideMode)
}

// checkVpnRoutable refuses to turn the VPN on when it would route no one:
// lan_mode selected with no client listed, which the daemon refuses.
func (self *Cli) checkVpnRoutable() int {
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	if cfg.LanMode == LanModeSelected && len(cfg.ClientNets) == 0 && len(cfg.ClientMacs) == 0 {
		fmt.Fprintln(self.Stderr, "lan_mode is selected and no client is listed, so the VPN would route no one. Add a client first:\n"+
			"  uci add_list urnetwork.main.client=192.168.1.23 && uci commit urnetwork\n"+
			"or route every client: uci set urnetwork.main.lan_mode=all && uci commit urnetwork")
		return exitFailed
	}
	return exitOk
}

// apply writes options of the main section with uci, commits, checks the
// result, and reloads the service.
func (self *Cli) apply(options [][2]string) int {
	dir, pkg := filepath.Dir(self.ConfigPath), filepath.Base(self.ConfigPath)
	uci := func(args ...string) error {
		_, err := self.Runner.Run("uci", append([]string{"-c", dir}, args...), "")
		return err
	}
	// the section first, in case the file has none
	if err := uci("set", pkg+".main=urnetwork"); err != nil {
		fmt.Fprintf(self.Stderr, "Not changed: %v\n", err)
		return exitFailed
	}
	for _, o := range options {
		if err := uci("set", pkg+".main."+o[0]+"="+o[1]); err != nil {
			uci("revert", pkg)
			fmt.Fprintf(self.Stderr, "Not changed: %v\n", err)
			return exitFailed
		}
	}
	if err := uci("commit", pkg); err != nil {
		fmt.Fprintf(self.Stderr, "Not changed: %v\n", err)
		return exitFailed
	}
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintf(self.Stderr, "The configuration does not read back: %v\n", err)
		return exitFailed
	}
	fmt.Fprintf(self.Stdout, "Saved: mode %s, VPN %s, provide %s.\n", modeOf(cfg), onOff(cfg.Vpn), cfg.ProvideMode)
	self.reloadService()
	return exitOk
}

// reloadService applies the configuration now: procd restarts the daemon
// when its configuration changed, or starts it; without procd, a running
// daemon reloads itself.
func (self *Cli) reloadService() {
	if _, err := self.Runner.Run(self.InitScript, []string{"reload"}, ""); err == nil {
		fmt.Fprintln(self.Stdout, "Applied.")
		return
	}
	if _, err := ControlCall(self.SocketPath, "reload", self.Settings.ControlCallTimeout); err == nil {
		fmt.Fprintln(self.Stdout, "Applied.")
		return
	}
	fmt.Fprintln(self.Stdout, "The daemon is not running; it applies the change when it starts: /etc/init.d/urnetwork start")
}
