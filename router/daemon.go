package router

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"
)

// Device is the URnetwork device the daemon drives: the sdk's DeviceLocal in
// production (device_sdk.go), a fake in tests.
type Device interface {
	// SetProvideMode sets the provide control mode (never, network, always).
	SetProvideMode(mode string)
	// Connect selects the exit: "" for the best available, or a country code.
	Connect(ctx context.Context, location string) error
	// StartTunnel hands the open tunnel fd to the device's packet loop; the
	// device owns and closes it from then on.
	StartTunnel(fd int) error
	// TunnelDone closes when the packet loop ends.
	TunnelDone() <-chan struct{}
	// Facts are the tunnel's addresses and in-tunnel resolvers.
	Facts() TunnelFacts
	ClientId() string
	Close()
}

// DeviceFactory builds the device for a sign-in.
type DeviceFactory func(c *Config, jwt string, version string) (Device, error)

// TunOpener opens the tunnel device and returns its fd.
type TunOpener func(name string) (int, error)

// Settings tunes the daemon. Every value is set by DefaultSettings.
type Settings struct {
	// ControlIdleTimeout drops a control connection idle this long.
	ControlIdleTimeout time.Duration
	// ControlCallTimeout bounds one command-line call to the daemon.
	ControlCallTimeout time.Duration
	// ConnectTimeout bounds resolving and setting the exit location.
	ConnectTimeout time.Duration
}

// DefaultSettings returns a new Settings.
func DefaultSettings() *Settings {
	return &Settings{
		ControlIdleTimeout: 30 * time.Second,
		ControlCallTimeout: 10 * time.Second,
		ConnectTimeout:     60 * time.Second,
	}
}

// Daemon owns the device, the tunnel and the LAN routing. Its methods are
// safe for concurrent use: the control socket calls status and reload while
// Run waits.
type Daemon struct {
	configPath    string
	daemonVersion string
	settings      *Settings
	runner        Runner
	newDevice     DeviceFactory
	openTun       TunOpener
	logger        *log.Logger

	// lifecycleLock serializes reloads and the final stop; stateLock guards
	// the fields below and is never held across device or command work
	lifecycleLock sync.Mutex
	stateLock     sync.Mutex
	cfg           *Config
	device        Device
	routed        bool
	current       Status
	// failed carries a tunnel that died under a running daemon, which then
	// exits so procd restarts it
	failed chan error
}

// NewDaemon makes a daemon; Run starts it.
func NewDaemon(configPath, version string, settings *Settings, runner Runner, newDevice DeviceFactory, openTun TunOpener, logger *log.Logger) *Daemon {
	return &Daemon{configPath: configPath, daemonVersion: version, settings: settings, runner: runner,
		newDevice: newDevice, openTun: openTun, logger: logger, failed: make(chan error, 1)}
}

// Run serves the control socket and keeps the device up until ctx ends, then
// tears down (keeping the routing when the kill switch is on).
func (self *Daemon) Run(ctx context.Context, socketPath string) error {
	l, err := listenControl(socketPath)
	if err != nil {
		return err
	}
	defer os.Remove(socketPath)
	defer l.Close()
	go serveControl(l, self, self.settings.ControlIdleTimeout)
	if err := self.reload(); err != nil {
		self.logger.Printf("start: %v", err)
	}
	var failure error
	select {
	case <-ctx.Done():
	case failure = <-self.failed:
		self.logger.Print(failure)
	}
	self.lifecycleLock.Lock()
	defer self.lifecycleLock.Unlock()
	self.stop(true)
	return failure
}

// version is the daemon's version, for hello.
func (self *Daemon) version() string { return self.daemonVersion }

func (self *Daemon) status() Status {
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	s := self.current
	s.DaemonVersion = self.daemonVersion
	return s
}

// stop closes the device and, unless keepKillSwitch applies, removes the
// routing. final is the daemon's own exit.
func (self *Daemon) stop(final bool) {
	var device Device
	var cfg *Config
	var routed bool
	func() {
		self.stateLock.Lock()
		defer self.stateLock.Unlock()
		device, cfg, routed = self.device, self.cfg, self.routed
		self.device, self.routed = nil, false
		self.current.TunnelState = TunnelOff
		self.current.ProviderRunning = false
	}()
	if routed && !(final && cfg != nil && cfg.KillSwitch) {
		ClearRouting(self.runner)
	}
	if device != nil {
		device.Close()
	}
}

// reload re-reads the configuration and the sign-in and rebuilds everything.
func (self *Daemon) reload() error {
	self.lifecycleLock.Lock()
	defer self.lifecycleLock.Unlock()
	self.stop(false)
	cfg, err := LoadConfig(self.configPath)
	if err != nil {
		self.setError(fmt.Sprintf("configuration: %v", err))
		return err
	}
	jwt, err := LoadJwt(cfg.StateDir)
	if err != nil {
		self.setError(fmt.Sprintf("state: %v", err))
		return err
	}
	func() {
		self.stateLock.Lock()
		defer self.stateLock.Unlock()
		self.cfg = cfg
		self.current = Status{SignedIn: jwt != "", TunnelState: TunnelOff, ProviderMode: cfg.ProvideMode, Vpn: cfg.Vpn,
			LanMode: cfg.LanMode, Location: cfg.Location, KillSwitch: cfg.KillSwitch, Ipv6: cfg.Ipv6}
	}()
	if !cfg.Vpn {
		// nothing routes, kill switch or not: leave nothing behind from an
		// earlier run
		ClearRouting(self.runner)
	}
	if jwt == "" {
		return nil
	}
	device, err := self.newDevice(cfg, jwt, self.daemonVersion)
	if err != nil {
		self.setError(fmt.Sprintf("device: %v", err))
		return err
	}
	device.SetProvideMode(cfg.ProvideMode)
	func() {
		self.stateLock.Lock()
		defer self.stateLock.Unlock()
		self.device = device
		self.current.ClientId = device.ClientId()
		self.current.ProviderRunning = cfg.ProvideMode != ProvideNever
	}()
	if !cfg.Vpn {
		return nil
	}
	if err := self.startTunnel(cfg, device); err != nil {
		self.setError(fmt.Sprintf("tunnel: %v", err))
		return err
	}
	return nil
}

func (self *Daemon) startTunnel(cfg *Config, device Device) error {
	fd, err := self.openTun(cfg.TunDevice)
	if err != nil {
		return err
	}
	if err := device.StartTunnel(fd); err != nil {
		return err
	}
	facts := device.Facts()
	facts.Device = cfg.TunDevice
	if facts.Address4 == "" {
		return errors.New("the device gave the tunnel no IPv4 address")
	}
	if err := runAll(self.runner, TunnelCommands(cfg, facts)); err != nil {
		return err
	}
	if err := ApplyRouting(self.runner, cfg, facts); err != nil {
		ClearRouting(self.runner)
		return err
	}
	func() {
		self.stateLock.Lock()
		defer self.stateLock.Unlock()
		self.routed = true
		self.current.TunnelState = TunnelUp
	}()
	go func() {
		<-device.TunnelDone()
		self.stateLock.Lock()
		current := self.device == device
		self.stateLock.Unlock()
		if current {
			select {
			case self.failed <- errors.New("the tunnel's packet loop ended"):
			default:
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), self.settings.ConnectTimeout)
	defer cancel()
	if err := device.Connect(ctx, cfg.Location); err != nil {
		self.setError(fmt.Sprintf("location %q: %v", cfg.Location, err))
	}
	return nil
}

func (self *Daemon) setError(message string) {
	self.logger.Print(message)
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	self.current.Error = message
	if self.current.TunnelState == TunnelUp {
		return
	}
	if self.cfg != nil && self.cfg.Vpn {
		self.current.TunnelState = TunnelError
	}
}
