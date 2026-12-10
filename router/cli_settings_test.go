package router

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// scriptedRunner records commands and answers each from the first rule whose
// prefix matches the command line; uci set and commit write the UCI file the
// way uci does, so a test reads back what a command saved.
type scriptedRunner struct {
	mu       sync.Mutex
	commands []string
	rules    []scriptedRule
	// uciFile is the file uci -c <dir> commit <pkg> writes, "" for none
	uciFile string
	pending map[string]string
}

type scriptedRule struct {
	prefix string
	answer func(args []string) (string, error)
}

func (self *scriptedRunner) on(prefix string, answer func(args []string) (string, error)) {
	self.rules = append(self.rules, scriptedRule{prefix, answer})
}

func (self *scriptedRunner) Run(name string, args []string, stdin string) (string, error) {
	self.mu.Lock()
	line := strings.Join(append([]string{name}, args...), " ")
	self.commands = append(self.commands, line)
	rules := self.rules
	self.mu.Unlock()
	if name == "uci" && self.uciFile != "" {
		return self.uci(args)
	}
	for _, r := range rules {
		if strings.HasPrefix(line, r.prefix) {
			return r.answer(args)
		}
	}
	return "", nil
}

// uci emulates `uci -c <dir> set <pkg>.main[.<option>]=<value>` and commit.
func (self *scriptedRunner) uci(args []string) (string, error) {
	if len(args) < 3 || args[0] != "-c" {
		return "", errors.New("uci: unexpected arguments")
	}
	self.mu.Lock()
	defer self.mu.Unlock()
	if self.pending == nil {
		self.pending = map[string]string{}
	}
	switch args[2] {
	case "set":
		key, value, _ := strings.Cut(args[3], "=")
		parts := strings.Split(key, ".")
		if len(parts) == 3 {
			self.pending[parts[2]] = value
		}
	case "revert":
		self.pending = nil
	case "commit":
		b, err := os.ReadFile(self.uciFile)
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		for option, value := range self.pending {
			replaced := false
			for i, line := range lines {
				if words, _ := uciWords(line); len(words) == 3 && words[0] == "option" && words[1] == option {
					lines[i] = fmt.Sprintf("\toption %s '%s'", option, value)
					replaced = true
				}
			}
			if !replaced {
				lines = append(lines, fmt.Sprintf("\toption %s '%s'", option, value))
			}
		}
		self.pending = nil
		return "", os.WriteFile(self.uciFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	return "", nil
}

func (self *scriptedRunner) log() string {
	self.mu.Lock()
	defer self.mu.Unlock()
	return strings.Join(self.commands, "\n")
}

func settingsCli(t *testing.T, config string) (*Cli, *scriptedRunner) {
	t.Helper()
	c, _, _, _ := testCli(t, config)
	r := &scriptedRunner{uciFile: c.ConfigPath}
	c.Runner = r
	return c, r
}

// The root cause of settings that did not apply: `uci commit urnetwork` from
// a shell only writes the file, and nothing reloaded the daemon. set and mode
// commit with uci and then reload the service, in that order.
func TestCliSetCommitsAndReloadsTheService(t *testing.T) {
	c, r := settingsCli(t, "config urnetwork 'main'\n\toption vpn '0'\n")
	if code := c.Run([]string{"set", "vpn", "on"}); code != exitOk {
		t.Fatalf("exit %d: %s", code, c.Stderr)
	}
	dir := filepath.Dir(c.ConfigPath)
	want := []string{
		"uci -c " + dir + " set urnetwork.main=urnetwork",
		"uci -c " + dir + " set urnetwork.main.vpn=1",
		"uci -c " + dir + " commit urnetwork",
		"/etc/init.d/urnetwork reload",
	}
	if got := r.log(); got != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	cfg, err := LoadConfig(c.ConfigPath)
	if err != nil || !cfg.Vpn {
		t.Fatalf("%+v %v", cfg, err)
	}
	if out := c.Stdout.(fmt.Stringer).String(); !strings.Contains(out, "Applied.") {
		t.Fatal(out)
	}
}

func TestCliSetEverySetting(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		option string
		value  string
	}{
		{[]string{"vpn", "off"}, "vpn", "0"},
		{[]string{"provide", "always"}, "provide_mode", "always"},
		{[]string{"provide", "network"}, "provide_mode", "network"},
		{[]string{"provide", "never"}, "provide_mode", "never"},
		{[]string{"location", "DE"}, "location", "de"},
		{[]string{"location", "best"}, "location", ""},
		{[]string{"kill-switch", "on"}, "kill_switch", "1"},
		{[]string{"ipv6", "tunnel"}, "ipv6", "tunnel"},
		{[]string{"auto-update", "off"}, "auto_update", "0"},
	} {
		c, r := settingsCli(t, "config urnetwork 'main'\n")
		if code := c.Run(append([]string{"set"}, tc.args...)); code != exitOk {
			t.Fatalf("%v: exit %d", tc.args, code)
		}
		want := fmt.Sprintf("set urnetwork.main.%s=%s\n", tc.option, tc.value)
		if !strings.Contains(r.log()+"\n", want) {
			t.Errorf("%v: no %q in\n%s", tc.args, want, r.log())
		}
	}
}

func TestCliSetRefusesUnknownSettingsAndValues(t *testing.T) {
	for _, args := range [][]string{
		{"set", "vpn", "maybe"},
		{"set", "provide", "sometimes"},
		{"set", "location", "germany"},
		{"set", "colour", "blue"},
		{"set", "vpn"},
	} {
		c, r := settingsCli(t, "config urnetwork 'main'\n")
		if code := c.Run(args); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
		if r.log() != "" {
			t.Errorf("%v ran commands:\n%s", args, r.log())
		}
	}
}

func TestCliModeSetsVpnAndProvide(t *testing.T) {
	for _, tc := range []struct {
		mode, vpn, provide string
	}{
		{ModeLanVpn, "1", "never"},
		{ModeProvider, "0", "always"},
		{ModeBoth, "1", "always"},
		{ModeNeither, "0", "never"},
	} {
		c, r := settingsCli(t, "config urnetwork 'main'\n\toption vpn '0'\n\toption provide_mode 'network'\n")
		if code := c.Run([]string{"mode", tc.mode}); code != exitOk {
			t.Fatalf("%s: exit %d", tc.mode, code)
		}
		log := r.log()
		commit := strings.Index(log, " commit urnetwork")
		reload := strings.Index(log, "/etc/init.d/urnetwork reload")
		if !strings.Contains(log, "set urnetwork.main.vpn="+tc.vpn+"\n") || !strings.Contains(log, "set urnetwork.main.provide_mode="+tc.provide+"\n") ||
			commit < 0 || reload < commit {
			t.Fatalf("%s:\n%s", tc.mode, log)
		}
		out := c.Stdout.(fmt.Stringer).String()
		c.Stdout.(interface{ Reset() }).Reset()
		if code := c.Run([]string{"mode"}); code != exitOk || strings.TrimSpace(c.Stdout.(fmt.Stringer).String()) != tc.mode {
			t.Fatalf("%s: mode reads back %q (%s)", tc.mode, c.Stdout, out)
		}
	}
}

// The package's own default, before anyone chose a mode, is the apps':
// neither route the LAN nor provide.
func TestDefaultModeIsNeither(t *testing.T) {
	c, _ := settingsCli(t, "")
	os.Remove(c.ConfigPath)
	if code := c.Run([]string{"mode"}); code != exitOk || strings.TrimSpace(c.Stdout.(fmt.Stringer).String()) != ModeNeither {
		t.Fatalf("exit %d %q", code, c.Stdout)
	}
	b, err := os.ReadFile("../package/urnetwork/files/urnetwork.config")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(strings.NewReader(string(b)))
	if err != nil || modeOf(cfg) != ModeNeither || !cfg.AutoUpdate {
		t.Fatalf("the packaged configuration: %+v %v", cfg, err)
	}
}

func TestCliModeOnRefusesSelectedWithoutClients(t *testing.T) {
	c, r := settingsCli(t, "config urnetwork 'main'\n\toption lan_mode 'selected'\n")
	for _, args := range [][]string{{"mode", ModeBoth}, {"set", "vpn", "on"}} {
		if code := c.Run(args); code != exitFailed || !strings.Contains(c.Stderr.(fmt.Stringer).String(), "uci add_list urnetwork.main.client=") {
			t.Fatalf("%v: exit %d %s", args, code, c.Stderr)
		}
	}
	if r.log() != "" {
		t.Fatalf("refused, yet ran:\n%s", r.log())
	}
	// provider alone routes no one, so it is fine
	if code := c.Run([]string{"mode", ModeProvider}); code != exitOk {
		t.Fatalf("provider: exit %d %s", code, c.Stderr)
	}
}

// Without procd (the service cannot reload) a running daemon reloads itself;
// with neither, the change waits for the daemon's start and says so.
func TestCliSetWithoutTheServiceSaysWhenItApplies(t *testing.T) {
	c, r := settingsCli(t, "config urnetwork 'main'\n")
	r.on("/etc/init.d/urnetwork reload", func(args []string) (string, error) { return "", errors.New("Failed to connect to ubus") })
	if code := c.Run([]string{"set", "provide", "always"}); code != exitOk {
		t.Fatalf("exit %d", code)
	}
	if out := c.Stdout.(fmt.Stringer).String(); !strings.Contains(out, "applies the change when it starts") {
		t.Fatal(out)
	}
	cfg, _ := LoadConfig(c.ConfigPath)
	if cfg.ProvideMode != ProvideAlways {
		t.Fatalf("%+v", cfg)
	}
}

func TestCliStatusNamesHowToChangeSettings(t *testing.T) {
	for _, needle := range []string{"urnetwork set vpn on", "urnetwork set auto-update off"} {
		if !regexp.MustCompile(regexp.QuoteMeta(needle)).MatchString(readSource(t, "cli.go")) {
			t.Errorf("status does not name %q", needle)
		}
	}
	if strings.Contains(readSource(t, "cli.go"), "uci set urnetwork.main.vpn=1)") {
		t.Error("status still points at a bare uci set, which does not apply")
	}
}

func readSource(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
