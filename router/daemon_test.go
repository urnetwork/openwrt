package router

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner records commands; ip rule del fails once nothing is left, and
// failOn makes one command fail.
type fakeRunner struct {
	mu       sync.Mutex
	commands []string
	stdin    []string
	rules    int
	failOn   string
}

func (self *fakeRunner) Run(name string, args []string, stdin string) (string, error) {
	self.mu.Lock()
	defer self.mu.Unlock()
	line := strings.Join(append([]string{name}, args...), " ")
	self.commands = append(self.commands, line)
	if stdin != "" {
		self.stdin = append(self.stdin, stdin)
	}
	if self.failOn != "" && strings.HasPrefix(line, self.failOn) {
		return "", errors.New("failed: " + line)
	}
	switch {
	case strings.Contains(line, " rule add "):
		self.rules++
	case strings.Contains(line, " rule del "):
		if self.rules == 0 {
			return "", errors.New("no such rule")
		}
		self.rules--
	}
	return "", nil
}

func (self *fakeRunner) log() string {
	self.mu.Lock()
	defer self.mu.Unlock()
	return strings.Join(self.commands, "\n")
}

func (self *fakeRunner) reset() {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.commands = nil
}

type fakeDevice struct {
	mu         sync.Mutex
	provide    string
	location   *string
	tunnelFd   int
	closed     bool
	noAddress  bool
	tunnelDone chan struct{}
}

func (self *fakeDevice) TunnelDone() <-chan struct{} {
	self.mu.Lock()
	defer self.mu.Unlock()
	if self.tunnelDone == nil {
		self.tunnelDone = make(chan struct{})
	}
	return self.tunnelDone
}

// endTunnel ends the fake packet loop.
func (self *fakeDevice) endTunnel() {
	self.TunnelDone()
	self.mu.Lock()
	defer self.mu.Unlock()
	close(self.tunnelDone)
}

func (self *fakeDevice) SetProvideMode(mode string) {
	self.mu.Lock()
	self.provide = mode
	self.mu.Unlock()
}
func (self *fakeDevice) Connect(ctx context.Context, location string) error {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.location = &location
	return nil
}
func (self *fakeDevice) StartTunnel(fd int) error {
	self.mu.Lock()
	self.tunnelFd = fd
	self.mu.Unlock()
	return nil
}
func (self *fakeDevice) Facts() TunnelFacts {
	if self.noAddress {
		return TunnelFacts{}
	}
	return testFacts
}
func (self *fakeDevice) ClientId() string { return "client-1" }
func (self *fakeDevice) Close()           { self.mu.Lock(); self.closed = true; self.mu.Unlock() }

type daemonFixture struct {
	d       *Daemon
	runner  *fakeRunner
	devices []*fakeDevice
	jwts    []string
	tuns    []string
	config  string
	state   string
	socket  string
}

func newDaemonFixture(t *testing.T, config string, signedIn bool) *daemonFixture {
	t.Helper()
	dir := t.TempDir()
	f := &daemonFixture{runner: &fakeRunner{}, state: filepath.Join(dir, "state"), config: filepath.Join(dir, "urnetwork")}
	writeConfig := strings.ReplaceAll(config, "@STATE@", f.state)
	if err := os.WriteFile(f.config, []byte(writeConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if signedIn {
		if err := SaveJwt(f.state, "network-jwt"); err != nil {
			t.Fatal(err)
		}
	}
	// a short socket path: macOS caps unix socket paths near 104 bytes
	sock, err := os.MkdirTemp("/tmp", "urn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sock) })
	f.socket = filepath.Join(sock, "c.sock")
	newDevice := func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		device := &fakeDevice{}
		f.devices = append(f.devices, device)
		f.jwts = append(f.jwts, jwt)
		return device, nil
	}
	openTun := func(name string) (int, error) { f.tuns = append(f.tuns, name); return 42, nil }
	f.d = NewDaemon(f.config, "2026.11.28-1", DefaultSettings(), f.runner, newDevice, openTun, log.New(io.Discard, "", 0))
	return f
}

const vpnConfig = "config urnetwork 'main'\n\toption vpn '1'\n\toption provide_mode 'always'\n\toption state_dir '@STATE@'\n"

func TestDaemonSignedOutStartsNoDevice(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, false)
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	if len(f.devices) != 0 || len(f.tuns) != 0 || strings.Contains(f.runner.log(), "nft -f") {
		t.Fatalf("signed out: devices %d tuns %v\n%s", len(f.devices), f.tuns, f.runner.log())
	}
	if s := f.d.status(); s.SignedIn || s.TunnelState != TunnelOff || s.DaemonVersion != "2026.11.28-1" {
		t.Fatalf("%+v", s)
	}
}

func TestDaemonVpnRoutesTheLanAndConnects(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	if len(f.devices) != 1 || f.jwts[0] != "network-jwt" || strings.Join(f.tuns, ",") != "urnet0" {
		t.Fatalf("devices %d jwts %v tuns %v", len(f.devices), f.jwts, f.tuns)
	}
	device := f.devices[0]
	if device.provide != ProvideAlways || device.tunnelFd != 42 || device.location == nil || *device.location != "" {
		t.Fatalf("%+v", device)
	}
	log := f.runner.log()
	tun := strings.Index(log, "ip link set dev urnet0 up")
	nft := strings.Index(log, "nft -f -")
	rule := strings.Index(log, "ip -4 rule add fwmark 0x10000000/0x10000000 lookup 7300 priority 7300")
	if tun < 0 || nft < 0 || rule < 0 || !(tun < nft && nft < rule) {
		t.Fatalf("order: tunnel %d, nft %d, rule %d\n%s", tun, nft, rule, log)
	}
	if s := f.d.status(); !s.SignedIn || s.TunnelState != TunnelUp || s.ClientId != "client-1" || !s.ProviderRunning {
		t.Fatalf("%+v", s)
	}
	// stopping without the kill switch removes the routing and closes the device
	f.runner.reset()
	f.d.stop(true)
	if !device.closed || !strings.Contains(f.runner.log(), "ip -4 rule del priority 7300") || !strings.Contains(f.runner.log(), "nft delete table inet urnetwork") {
		t.Fatalf("stop:\n%s", f.runner.log())
	}
}

// With the kill switch the daemon's own exit keeps the rules, the marks and
// the unreachable route, so routed clients stay off the internet.
func TestDaemonKillSwitchKeepsTheRoutingAfterExit(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig+"\toption kill_switch '1'\n", true)
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.runner.log(), "ip -4 route replace unreachable default metric 4278198272 table 7300") {
		t.Fatalf("no unreachable route:\n%s", f.runner.log())
	}
	f.runner.reset()
	f.d.stop(true)
	if strings.Contains(f.runner.log(), "rule del") || strings.Contains(f.runner.log(), "nft delete") {
		t.Fatalf("the kill switch's routing was removed:\n%s", f.runner.log())
	}
	if !f.devices[0].closed {
		t.Fatal("the device stayed open")
	}
}

func TestDaemonReloadReplacesTheDevice(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	// a configuration change: no VPN any more
	os.WriteFile(f.config, []byte(strings.ReplaceAll("config urnetwork 'main'\n\toption state_dir '@STATE@'\n", "@STATE@", f.state)), 0o644)
	f.runner.reset()
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	if len(f.devices) != 2 || !f.devices[0].closed || f.devices[1].closed || len(f.tuns) != 1 {
		t.Fatalf("devices %d tuns %v", len(f.devices), f.tuns)
	}
	if !strings.Contains(f.runner.log(), "nft delete table inet urnetwork") || strings.Contains(f.runner.log(), "nft -f") {
		t.Fatalf("vpn off must clear and not route:\n%s", f.runner.log())
	}
	if f.devices[1].provide != ProvideNever {
		t.Fatalf("provide %q", f.devices[1].provide)
	}
}

// A tunnel whose packet loop dies under a running daemon ends Run with an
// error, so procd restarts the daemon instead of it reporting a dead tunnel
// as up; the routing is removed (no kill switch).
func TestDaemonExitsWhenTheTunnelDies(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	done := make(chan error, 1)
	go func() { done <- f.d.Run(context.Background(), f.socket) }()
	for i := 0; i < 500 && f.d.status().TunnelState != TunnelUp; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if s := f.d.status(); s.TunnelState != TunnelUp {
		t.Fatalf("%+v", s)
	}
	f.devices[0].endTunnel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "packet loop ended") {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept going with a dead tunnel")
	}
	if !f.devices[0].closed || !strings.Contains(f.runner.log(), "nft delete table inet urnetwork") {
		t.Fatalf("not torn down:\n%s", f.runner.log())
	}
}

// Turning the VPN off clears a kill switch's routing too.
func TestDaemonVpnOffClearsKillSwitchRouting(t *testing.T) {
	f := newDaemonFixture(t, "config urnetwork 'main'\n\toption kill_switch '1'\n\toption state_dir '@STATE@'\n", true)
	if err := f.d.reload(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.runner.log(), "nft delete table inet urnetwork") || strings.Contains(f.runner.log(), "nft -f") {
		t.Fatalf("vpn off with the kill switch set:\n%s", f.runner.log())
	}
}

func TestDaemonRefusesATunnelWithoutAnAddress(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	f.d.newDevice = func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		device := &fakeDevice{noAddress: true}
		f.devices = append(f.devices, device)
		return device, nil
	}
	if err := f.d.reload(); err == nil {
		t.Fatal("a tunnel with no address was accepted")
	}
	if s := f.d.status(); s.TunnelState != TunnelError || s.Error == "" {
		t.Fatalf("%+v", s)
	}
	if strings.Contains(f.runner.log(), "nft -f") {
		t.Fatalf("routing was applied:\n%s", f.runner.log())
	}
}

// A failed routing step removes what was installed and reports the error.
func TestDaemonRoutingFailureLeavesNothing(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	f.runner.failOn = "ip -4 rule add fwmark 0x10000000/0x10000000 lookup 7300"
	if err := f.d.reload(); err == nil {
		t.Fatal("a failed rule was accepted")
	}
	log := f.runner.log()
	if !strings.HasSuffix(log, "nft delete table inet urnetwork") {
		t.Fatalf("not cleared after the failure:\n%s", log)
	}
}

// The control socket serves status and reload to the command line.
func TestControlSocketStatusAndReload(t *testing.T) {
	f := newDaemonFixture(t, vpnConfig, true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.d.Run(ctx, f.socket) }()
	defer func() {
		cancel()
		<-done
	}()
	var reply *controlReply
	var err error
	for i := 0; i < 100; i++ {
		if reply, err = ControlCall(f.socket, "status", time.Second); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || reply.Status == nil || !reply.Status.SignedIn {
		t.Fatalf("%+v %v", reply, err)
	}
	if fi, err := os.Stat(f.socket); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v %v", fi, err)
	}
	if _, err := ControlCall(f.socket, "reload", time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := ControlCall(f.socket, "frobnicate", time.Second); err == nil || !strings.Contains(err.Error(), "unknown verb") {
		t.Fatalf("unknown verb: %v", err)
	}
	if hello, err := ControlCall(f.socket, "hello", time.Second); err != nil || hello.ProtocolVersion != ControlProtocolVersion || hello.DaemonVersion != "2026.11.28-1" {
		t.Fatalf("hello %+v %v", hello, err)
	}
}

// syncBuffer is a log sink the daemon's goroutines and the test share.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (self *syncBuffer) Write(p []byte) (int, error) {
	self.mu.Lock()
	defer self.mu.Unlock()
	return self.buf.Write(p)
}

func (self *syncBuffer) String() string {
	self.mu.Lock()
	defer self.mu.Unlock()
	return self.buf.String()
}

const provideConfig = "config urnetwork 'main'\n\toption provide_mode 'always'\n\toption state_dir '@STATE@'\n"

// A start that fails while signed in (the WAN or DNS not up yet after a boot,
// the account refusing the router for now) is tried again by itself, and each
// failed try logs its reason. The daemon used to log the failure once and then
// wait, running, for a reload nobody sent: signed in, never on the account,
// and nothing in the log once logd's ring had turned over.
func TestDaemonRetriesAFailedStartUntilTheRouterIsOnTheAccount(t *testing.T) {
	f := newDaemonFixture(t, provideConfig, true)
	settings := DefaultSettings()
	settings.StartRetryMin = time.Millisecond
	settings.StartRetryMax = 2 * time.Millisecond
	logs := &syncBuffer{}
	attempts := make(chan int, 16)
	count := 0
	newDevice := func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		count++
		attempts <- count
		if count < 3 {
			return nil, errors.New("register this router: lookup api.example: no such host")
		}
		device := &fakeDevice{}
		f.devices = append(f.devices, device)
		return device, nil
	}
	f.d = NewDaemon(f.config, "2026.12.15-1", settings, f.runner, newDevice, func(string) (int, error) { return 0, errors.New("no tun") }, log.New(logs, "", 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.d.Run(ctx, f.socket) }()
	for want := 1; want <= 3; want++ {
		select {
		case got := <-attempts:
			if got != want {
				t.Fatalf("attempt %d, want %d", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the daemon never tried again after %d failed starts\n%s", want-1, logs)
		}
	}
	// the third start holds the lifecycle until it has published its device
	f.d.lifecycleLock.Lock()
	f.d.lifecycleLock.Unlock()
	s := f.d.status()
	if s.ClientId != "client-1" || s.Error != "" || !s.ProviderRunning || f.d.retryDelay() != 0 {
		t.Fatalf("after the retries: %+v, retry %s", s, f.d.retryDelay())
	}
	if strings.Count(logs.String(), "no such host") != 2 || !strings.Contains(logs.String(), "started as client client-1") {
		t.Fatalf("log:\n%s", logs)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !f.devices[0].closed {
		t.Fatal("the device stayed open")
	}
	select {
	case n := <-attempts:
		t.Fatalf("a start (%d) after the router was on the account", n)
	default:
	}
}

// The status says why a signed-in router is not on the account, and the
// failures back off: StartRetryMin, doubled per failure, up to StartRetryMax.
func TestDaemonStartFailureIsTheStatusError(t *testing.T) {
	f := newDaemonFixture(t, provideConfig, true)
	f.d.newDevice = func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		return nil, &clientRefusedError{message: "Too many clients."}
	}
	var delays []time.Duration
	for i := 0; i < 8; i++ {
		// the first is a reload, the others Run's retries
		if err := f.d.reloadAs(0 < i); err == nil {
			t.Fatal("a failed start reloaded without an error")
		}
		delays = append(delays, f.d.retryDelay())
	}
	if s := f.d.status(); !s.SignedIn || s.ClientId != "" || !strings.Contains(s.Error, "not on the account yet") || !strings.Contains(s.Error, "Too many clients.") {
		t.Fatalf("%+v", s)
	}
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("delays %v, want %v", delays, want)
		}
	}
	// a reload (a login, a configuration change) tries at once and starts over
	f.d.reload()
	if delay := f.d.retryDelay(); delay != 15*time.Second {
		t.Fatalf("after a reload: %s", delay)
	}
}

// Stopping the daemon cancels a start in progress (a registration waiting on
// the network), so a stop or restart does not wait out the start's timeout.
func TestDaemonStopCancelsAStartInProgress(t *testing.T) {
	f := newDaemonFixture(t, provideConfig, true)
	started := make(chan struct{})
	f.d.newDevice = func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.d.Run(ctx, f.socket) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop waited for the start")
	}
}
