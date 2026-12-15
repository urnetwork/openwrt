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

// DeviceFactory builds the device for the saved sign-in, registering this
// router as the account's client when it is not one yet (client_sign_in.go);
// ctx bounds that.
type DeviceFactory func(ctx context.Context, c *Config, jwt string, version string) (Device, error)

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
	// StartTimeout bounds one device start, the client registration of a
	// new sign-in included.
	StartTimeout time.Duration
	// StartRetryMin is the wait before trying again after a device start
	// failed while signed in (no network yet at boot, DNS not up, the
	// account refused the router for now); it doubles with each failure in a
	// row up to StartRetryMax. A reload tries at once and starts over.
	StartRetryMin time.Duration
	StartRetryMax time.Duration
	// LoginWaitTimeout bounds how long `urnetwork login` waits for the
	// daemon to start with the new sign-in; longer than StartTimeout.
	LoginWaitTimeout time.Duration
	// LogMaxBytes caps the daemon's own log file (log_file.go); the file
	// before it is kept as one older file.
	LogMaxBytes int64
}

// DefaultSettings returns a new Settings.
func DefaultSettings() *Settings {
	return &Settings{
		ControlIdleTimeout: 30 * time.Second,
		ControlCallTimeout: 10 * time.Second,
		ConnectTimeout:     60 * time.Second,
		StartTimeout:       60 * time.Second,
		StartRetryMin:      15 * time.Second,
		StartRetryMax:      10 * time.Minute,
		LoginWaitTimeout:   90 * time.Second,
		LogMaxBytes:        64 * 1024,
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
	// startFailures counts device starts that failed in a row while signed
	// in; retryAfter is the wait before Run tries again (0: no retry)
	startFailures int
	retryAfter    time.Duration
	// reloaded wakes Run after every reload, so it sets its retry afresh
	reloaded chan struct{}
	// ctx ends with Run, and cancels a device start in progress
	ctx    context.Context
	cancel context.CancelFunc
}

// NewDaemon makes a daemon; Run starts it.
func NewDaemon(configPath, version string, settings *Settings, runner Runner, newDevice DeviceFactory, openTun TunOpener, logger *log.Logger) *Daemon {
	ctx, cancel := context.WithCancel(context.Background())
	return &Daemon{configPath: configPath, daemonVersion: version, settings: settings, runner: runner,
		newDevice: newDevice, openTun: openTun, logger: logger, failed: make(chan error, 1),
		reloaded: make(chan struct{}, 1), ctx: ctx, cancel: cancel}
}

// Run serves the control socket and keeps the device up until ctx ends, then
// tears down (keeping the routing when the kill switch is on). A device that
// failed to start while signed in is tried again, after StartRetryMin and then
// twice as long each time up to StartRetryMax, so a router that boots before
// its WAN or DNS works, or that the account refused for now, starts by itself
// once it can.
func (self *Daemon) Run(ctx context.Context, socketPath string) error {
	defer self.cancel()
	l, err := listenControl(socketPath)
	if err != nil {
		return err
	}
	defer os.Remove(socketPath)
	defer l.Close()
	go serveControl(l, self, self.settings.ControlIdleTimeout)
	go func() {
		select {
		case <-ctx.Done():
			// cancel a device start in progress, which holds the lifecycle
			self.cancel()
		case <-self.ctx.Done():
		}
	}()
	self.reload()
	var failure error
	for failure == nil && ctx.Err() == nil {
		var retry <-chan time.Time
		if delay := self.retryDelay(); 0 < delay {
			retry = time.After(delay)
		}
		select {
		case <-ctx.Done():
		case failure = <-self.failed:
			self.logger.Print(failure)
		case <-self.reloaded:
		case <-retry:
			self.reloadAs(true)
		}
	}
	self.lifecycleLock.Lock()
	defer self.lifecycleLock.Unlock()
	self.stop(true)
	return failure
}

// retryDelay is the wait before the next device start, 0 for none.
func (self *Daemon) retryDelay() time.Duration {
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	return self.retryAfter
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
// Its error is also the status's error. It starts the retries over.
func (self *Daemon) reload() error {
	return self.reloadAs(false)
}

// reloadAs is a reload, or Run's retry of a failed start (retry), which keeps
// counting the failures in a row.
func (self *Daemon) reloadAs(retry bool) error {
	self.lifecycleLock.Lock()
	defer self.lifecycleLock.Unlock()
	defer func() {
		select {
		case self.reloaded <- struct{}{}:
		default:
		}
	}()
	self.stop(false)
	if !retry {
		self.setRetry(false)
	}
	cfg, err := LoadConfig(self.configPath)
	if err != nil {
		// fixed by an edit, whose reload restarts the daemon
		self.setRetry(false)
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
		self.setRetry(false)
		self.logger.Print("signed out: urnetwork login <auth code>")
		return nil
	}
	device, err := func() (Device, error) {
		ctx, cancel := context.WithTimeout(self.ctx, self.settings.StartTimeout)
		defer cancel()
		return self.newDevice(ctx, cfg, jwt, self.daemonVersion)
	}()
	if err != nil {
		// tried again by Run; the line repeats with each try, so the log
		// keeps the reason
		delay := self.setRetry(true)
		self.setError(fmt.Sprintf("this router is not on the account yet (trying again in %s): %v", delay, err))
		return err
	}
	self.setRetry(false)
	device.SetProvideMode(cfg.ProvideMode)
	func() {
		self.stateLock.Lock()
		defer self.stateLock.Unlock()
		self.device = device
		self.current.ClientId = device.ClientId()
		self.current.ProviderRunning = cfg.ProvideMode != ProvideNever
	}()
	self.logger.Printf("started as client %s, provide %s, vpn %s", firstNonEmpty(device.ClientId(), "(none)"), cfg.ProvideMode, onOff(cfg.Vpn))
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

// setRetry records a failed device start (failed) and returns the wait
// before the next try, or clears the retry.
func (self *Daemon) setRetry(failed bool) time.Duration {
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	if !failed {
		self.startFailures = 0
		self.retryAfter = 0
		return 0
	}
	self.startFailures += 1
	delay := self.settings.StartRetryMin
	for i := 1; i < self.startFailures && delay < self.settings.StartRetryMax; i += 1 {
		delay *= 2
	}
	if self.settings.StartRetryMax < delay {
		delay = self.settings.StartRetryMax
	}
	self.retryAfter = delay
	return delay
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
