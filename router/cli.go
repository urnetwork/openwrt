package router

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/urnetwork/connect"
	"github.com/urnetwork/sdk"
)

// DefaultConfigPath is the UCI file.
const DefaultConfigPath = "/etc/config/urnetwork"

// apiUrl is the operator's API, as the provider uses it.
const apiUrl = "https://api.bringyour.com"

// Exit codes for scripts.
const (
	exitOk         = 0
	exitFailed     = 1
	exitUsage      = 2
	exitNotRunning = 3
)

// Cli is what the commands need; Main fills it with the real things.
type Cli struct {
	Version    string
	ConfigPath string
	SocketPath string
	Settings   *Settings
	Runner     Runner
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	// Login exchanges an auth code for the network sign-in (by_jwt).
	Login func(ctx context.Context, authCode string) (string, error)
	// RunDaemon runs the daemon until a signal.
	RunDaemon func(c *Cli) int
}

const usage = `usage: urnetwork <command>

  login [<auth code>]   sign this router in (asks for the code when none is given)
  logout                sign out and forget this router's identity
  status [--json]       what the daemon is doing
  diagnose              the configuration, the routing it installs and what is installed now
  revert                remove the LAN routing (after a crash, or to lift the kill switch)
  reload                have the running daemon re-read its configuration and sign-in
  version               this build's version
  daemon                run the daemon (procd runs it: /etc/init.d/urnetwork)

Settings are UCI: /etc/config/urnetwork, then /etc/init.d/urnetwork reload.
`

// Main runs one command and returns the exit code.
func Main(args []string, version string) int {
	c := &Cli{Version: version, ConfigPath: DefaultConfigPath, SocketPath: DefaultControlSocket, Settings: DefaultSettings(),
		Runner: ExecRunner{}, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Login: apiLogin, RunDaemon: runDaemon}
	return c.Run(args)
}

// Run dispatches a command.
func (self *Cli) Run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(self.Stderr, usage)
		return exitUsage
	}
	command, rest := args[0], args[1:]
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&self.ConfigPath, "config", self.ConfigPath, "UCI configuration file")
	fs.StringVar(&self.SocketPath, "socket", self.SocketPath, "control socket")
	asJson := fs.Bool("json", false, "status: JSON")
	if err := fs.Parse(rest); err != nil {
		fmt.Fprintf(self.Stderr, "%s: %v\n\n%s", command, err, usage)
		return exitUsage
	}
	switch command {
	case "version", "--version", "-v":
		fmt.Fprintln(self.Stdout, firstNonEmpty(self.Version, "development build"))
		return exitOk
	case "help", "--help", "-h":
		fmt.Fprint(self.Stdout, usage)
		return exitOk
	case "daemon":
		return self.RunDaemon(self)
	case "login":
		return self.login(fs.Args())
	case "logout":
		return self.logout()
	case "status":
		return self.status(*asJson)
	case "diagnose":
		return self.diagnose()
	case "reload":
		if _, err := ControlCall(self.SocketPath, "reload", self.Settings.ControlCallTimeout); err != nil {
			fmt.Fprintf(self.Stderr, "The urnetwork daemon did not reload: %v\n", err)
			return exitNotRunning
		}
		return exitOk
	case "revert":
		ClearRouting(self.Runner)
		fmt.Fprintln(self.Stdout, "Removed the LAN routing: rules, table "+fmt.Sprint(routeTable)+" and the inet "+nftTable+" nft table.")
		return exitOk
	}
	fmt.Fprintf(self.Stderr, "unknown command %q\n\n%s", command, usage)
	return exitUsage
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (self *Cli) config() (*Config, error) {
	return LoadConfig(self.ConfigPath)
}

func (self *Cli) login(args []string) int {
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	code := ""
	if len(args) > 0 {
		code = args[0]
	} else {
		fmt.Fprint(self.Stdout, "Auth code (from your URnetwork app or account page): ")
		line, _ := bufio.NewReader(self.Stdin).ReadString('\n')
		code = line
	}
	code = strings.TrimSpace(code)
	if code == "" {
		fmt.Fprintln(self.Stderr, "no auth code")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), self.Settings.ConnectTimeout)
	defer cancel()
	jwt, err := self.Login(ctx, code)
	if err != nil {
		fmt.Fprintf(self.Stderr, "Not signed in: %v\n", err)
		return exitFailed
	}
	if err := SaveJwt(cfg.StateDir, jwt); err != nil {
		fmt.Fprintf(self.Stderr, "Not signed in: %v\n", err)
		return exitFailed
	}
	fmt.Fprintln(self.Stdout, "Signed in.")
	self.reloadDaemon()
	return exitOk
}

func (self *Cli) logout() int {
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	if err := Logout(cfg.StateDir); err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	fmt.Fprintln(self.Stdout, "Signed out; this router's identity is removed.")
	self.reloadDaemon()
	return exitOk
}

// reloadDaemon tells a running daemon to pick up a sign-in change.
func (self *Cli) reloadDaemon() {
	if _, err := ControlCall(self.SocketPath, "reload", self.Settings.ControlCallTimeout); err != nil {
		fmt.Fprintln(self.Stdout, "The daemon picks it up when it starts: /etc/init.d/urnetwork start")
	}
}

func (self *Cli) status(asJson bool) int {
	reply, err := ControlCall(self.SocketPath, "status", self.Settings.ControlCallTimeout)
	if err != nil || reply.Status == nil {
		fmt.Fprintln(self.Stderr, "The urnetwork daemon is not running: /etc/init.d/urnetwork start")
		return exitNotRunning
	}
	s := reply.Status
	if asJson {
		b, _ := json.MarshalIndent(s, "", "  ")
		fmt.Fprintln(self.Stdout, string(b))
		return exitOk
	}
	row := func(label, value string) { fmt.Fprintf(self.Stdout, "  %-12s %s\n", label, value) }
	row("Version", s.DaemonVersion)
	if !s.SignedIn {
		row("Signed in", "no: urnetwork login <auth code>")
	} else {
		row("Signed in", "yes, client "+firstNonEmpty(s.ClientId, "(registering)"))
	}
	if s.Vpn {
		lan := "all LAN clients"
		if s.LanMode == LanModeSelected {
			lan = "the listed clients"
		}
		row("VPN", fmt.Sprintf("%s for %s, exit %s, IPv6 %s, kill switch %s", s.TunnelState, lan, firstNonEmpty(strings.ToUpper(s.Location), "best available"), s.Ipv6, onOff(s.KillSwitch)))
	} else {
		row("VPN", "off (uci set urnetwork.main.vpn=1)")
	}
	row("Provide", s.ProviderMode)
	if s.Error != "" {
		row("Error", s.Error)
	}
	return exitOk
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// diagnose prints the configuration, the plan and what the router has now.
func (self *Cli) diagnose() int {
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintf(self.Stdout, "configuration %s: %v\n", self.ConfigPath, err)
		return exitFailed
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	fmt.Fprintf(self.Stdout, "configuration %s:\n%s\n\n", self.ConfigPath, b)
	facts := TunnelFacts{Device: cfg.TunDevice, Address4: "<tunnel IPv4>", Address6: "<tunnel IPv6>", Prefix6: 64, Dns4: sdk.GetDefaultTunnelDnsAddressIpv4(), Dns6: sdk.GetDefaultTunnelDnsAddressIpv6()}
	if cfg.Vpn {
		fmt.Fprintln(self.Stdout, "routing while the tunnel is up:")
		for _, c := range RoutingCommands(cfg, facts) {
			fmt.Fprintln(self.Stdout, "  "+strings.Join(c, " "))
		}
		fmt.Fprintln(self.Stdout, "\nnft:\n"+NftRuleset(cfg, facts))
	} else {
		fmt.Fprintln(self.Stdout, "vpn is off: no LAN routing")
	}
	for _, c := range [][]string{
		{"ip", "-4", "rule", "show"}, {"ip", "-6", "rule", "show"},
		{"ip", "-4", "route", "show", "table", fmt.Sprint(routeTable)}, {"ip", "-6", "route", "show", "table", fmt.Sprint(routeTable)},
		{"ip", "addr", "show", "dev", cfg.TunDevice}, {"nft", "list", "table", "inet", nftTable},
	} {
		out, err := self.Runner.Run(c[0], c[1:], "")
		fmt.Fprintf(self.Stdout, "$ %s\n", strings.Join(c, " "))
		if err != nil {
			fmt.Fprintf(self.Stdout, "  (%v)\n", err)
		}
		if out != "" {
			fmt.Fprint(self.Stdout, out)
		}
	}
	return exitOk
}

// apiLogin is the provider's auth-code sign-in (urfoundation/sn
// miner/run.go networkLogin).
func apiLogin(ctx context.Context, authCode string) (string, error) {
	strategy := connect.NewClientStrategyWithDefaults(ctx)
	defer strategy.Close()
	api := sdk.NewApi(ctx, strategy, apiUrl)
	defer func() { _ = api.CloseAndWait(context.Background()) }()
	result, err := api.AuthCodeLoginSyncWithContext(ctx, &sdk.AuthCodeLoginArgs{AuthCode: authCode})
	if err != nil {
		return "", err
	}
	if result.Error != nil {
		return "", errors.New(result.Error.Message)
	}
	if result.Jwt == "" {
		return "", errors.New("the platform returned no sign-in")
	}
	return result.Jwt, nil
}

// runDaemon runs the daemon with the sdk device until SIGTERM or SIGINT.
func runDaemon(c *Cli) int {
	logger := log.New(c.Stderr, "urnetworkd: ", 0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	d := NewDaemon(c.ConfigPath, c.Version, c.Settings, c.Runner, NewSdkDevice, OpenTun, logger)
	if err := d.Run(ctx, c.SocketPath); err != nil {
		logger.Print(err)
		return exitFailed
	}
	return exitOk
}
