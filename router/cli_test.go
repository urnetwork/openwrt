package router

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testCli(t *testing.T, config string) (*Cli, *bytes.Buffer, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	path := filepath.Join(dir, "urnetwork")
	os.WriteFile(path, []byte(strings.ReplaceAll(config, "@STATE@", state)), 0o644)
	var out, errOut bytes.Buffer
	c := &Cli{Version: "2026.11.28-1", ConfigPath: path, SocketPath: filepath.Join(dir, "none.sock"), Settings: DefaultSettings(),
		Runner: &fakeRunner{}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Root: filepath.Join(dir, "root"), InitScript: "/etc/init.d/urnetwork", Feed: testFeedPins,
		Login: func(ctx context.Context, code string) (string, error) {
			if code != "good-code" {
				return "", errors.New("invalid auth code")
			}
			return "network-jwt", nil
		},
		RunDaemon: func(c *Cli) int { return 0 }}
	return c, &out, &errOut, state
}

func TestCliLoginSavesThePrivateSignIn(t *testing.T) {
	c, out, _, state := testCli(t, "config urnetwork 'main'\n\toption state_dir '@STATE@'\n")
	if code := c.Run([]string{"login", "good-code"}); code != exitOk {
		t.Fatalf("exit %d", code)
	}
	if jwt, err := LoadJwt(state); err != nil || jwt != "network-jwt" {
		t.Fatalf("%q %v", jwt, err)
	}
	fi, _ := os.Stat(filepath.Join(state, jwtFile))
	di, _ := os.Stat(state)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes %v %v", fi.Mode(), di.Mode())
	}
	if !strings.Contains(out.String(), "Signed in.") || !strings.Contains(out.String(), "/etc/init.d/urnetwork start") {
		t.Fatalf("%s", out)
	}
	// a refused code saves nothing over the sign-in
	if code := c.Run([]string{"login", "bad-code"}); code != exitFailed {
		t.Fatalf("exit %d", code)
	}
	if jwt, _ := LoadJwt(state); jwt != "network-jwt" {
		t.Fatal("a refused login changed the sign-in")
	}
}

func TestCliLogoutForgetsTheIdentity(t *testing.T) {
	c, _, _, state := testCli(t, "config urnetwork 'main'\n\toption state_dir '@STATE@'\n")
	SaveJwt(state, "network-jwt")
	SaveKeyMaterial(state, &KeyMaterial{ClientKeySeed: []byte("seed"), ProvideTlsCertificatePem: []byte("crt"), ProvideTlsPrivateKeyPem: []byte("key")})
	if code := c.Run([]string{"logout"}); code != exitOk {
		t.Fatalf("exit %d", code)
	}
	if jwt, _ := LoadJwt(state); jwt != "" {
		t.Fatal("the sign-in survived logout")
	}
	if km, _ := LoadKeyMaterial(state); km != nil {
		t.Fatal("the identity survived logout")
	}
}

func TestCliStatusWithoutTheDaemon(t *testing.T) {
	c, _, errOut, _ := testCli(t, "")
	if code := c.Run([]string{"status"}); code != exitNotRunning || !strings.Contains(errOut.String(), "/etc/init.d/urnetwork start") {
		t.Fatalf("exit %d %s", code, errOut)
	}
}

func TestCliRevertAndUsage(t *testing.T) {
	c, out, _, _ := testCli(t, "")
	if code := c.Run([]string{"revert"}); code != exitOk || !strings.Contains(c.Runner.(*fakeRunner).log(), "nft delete table inet urnetwork") {
		t.Fatalf("revert exit %d\n%s", code, c.Runner.(*fakeRunner).log())
	}
	if code := c.Run(nil); code != exitUsage {
		t.Fatalf("no command: exit %d", code)
	}
	out.Reset()
	if code := c.Run([]string{"version"}); code != exitOk || strings.TrimSpace(out.String()) != "2026.11.28-1" {
		t.Fatalf("version %q", out)
	}
}

func TestKeyMaterialIsSavedOnceAndPrivate(t *testing.T) {
	dir := t.TempDir()
	first := &KeyMaterial{ClientKeySeed: []byte("seed-1"), ProvideTlsCertificatePem: []byte("crt-1"), ProvideTlsPrivateKeyPem: []byte("key-1")}
	if err := SaveKeyMaterial(dir, first); err != nil {
		t.Fatal(err)
	}
	if err := SaveKeyMaterial(dir, &KeyMaterial{ClientKeySeed: []byte("seed-2"), ProvideTlsCertificatePem: []byte("crt-2"), ProvideTlsPrivateKeyPem: []byte("key-2")}); err != nil {
		t.Fatal(err)
	}
	km, err := LoadKeyMaterial(dir)
	if err != nil || string(km.ClientKeySeed) != "seed-1" || string(km.ProvideTlsPrivateKeyPem) != "key-1" {
		t.Fatalf("%+v %v", km, err)
	}
	fi, _ := os.Stat(filepath.Join(dir, keyDir, provideKey))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
}

// `urnetwork login` says whether the router is on the account. It used to say
// "Signed in." when the auth code was good, and when the running daemon then
// failed to start with the sign-in it said the daemon would pick the sign-in up
// when it starts, hiding the daemon's error.
func TestCliLoginSaysWhetherTheRouterIsOnTheAccount(t *testing.T) {
	f := newDaemonFixture(t, provideConfig, false)
	var mu sync.Mutex
	refuse := true
	f.d.newDevice = func(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
		mu.Lock()
		defer mu.Unlock()
		if refuse {
			return nil, errors.New("byJwt does not contain claim client_id")
		}
		return &fakeDevice{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.d.Run(ctx, f.socket) }()
	defer func() {
		cancel()
		<-done
	}()
	for i := 0; i < 100; i++ {
		if _, err := ControlCall(f.socket, "status", time.Second); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var out, errOut bytes.Buffer
	c := &Cli{Version: "2026.12.15-1", ConfigPath: f.config, SocketPath: f.socket, Settings: DefaultSettings(),
		Runner: &fakeRunner{}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Login: func(ctx context.Context, code string) (string, error) { return "network-jwt", nil }}
	if code := c.Run([]string{"login", "good-code"}); code != exitOk {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Signed in.") || !strings.Contains(out.String(), "This router is not on your account yet") ||
		!strings.Contains(out.String(), "byJwt does not contain claim client_id") || strings.Contains(out.String(), "picks it up") {
		t.Fatalf("a failed start:\n%s", out.String())
	}
	mu.Lock()
	refuse = false
	mu.Unlock()
	out.Reset()
	if code := c.Run([]string{"login", "good-code"}); code != exitOk {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "This router is on your account: client client-1.") {
		t.Fatalf("a good start:\n%s", out.String())
	}
	out.Reset()
	if code := c.Run([]string{"status"}); code != exitOk || !strings.Contains(out.String(), "on your account as client client-1") {
		t.Fatalf("status exit %d:\n%s", code, out.String())
	}
}

// The daemon's own lines stay readable after logd's shared 64 KiB ring has
// turned over (a busy DNS forwarder does that in seconds): the daemon keeps
// them in its own capped file, which urnetwork log prints, older file first.
func TestDaemonLogFileKeepsItsLinesWithinItsCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log", "urnetwork.log")
	f, err := openLogFile(path, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
	logger := log.New(f, "urnetworkd: ", 0)
	for i := 0; i < 40; i++ {
		logger.Printf("start %02d failed: this router is not on the account yet", i)
	}
	for _, p := range []string{path, path + ".1"} {
		fi, err := os.Stat(p)
		if err != nil || 512 < fi.Size() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
	var out, errOut bytes.Buffer
	c := &Cli{LogPath: path, Settings: DefaultSettings(), Stdout: &out, Stderr: &errOut}
	if code := c.Run([]string{"log"}); code != exitOk {
		t.Fatalf("exit %d %s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	last := lines[len(lines)-1]
	if last != "2026-12-01 00:00:00Z urnetworkd: start 39 failed: this router is not on the account yet" {
		t.Fatalf("last line %q", last)
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] <= lines[i-1] {
			t.Fatalf("out of order:\n%s", out.String())
		}
	}
	if strings.Contains(out.String(), "start 00 ") {
		t.Fatal("the cap kept the oldest lines")
	}
	c.LogPath = filepath.Join(t.TempDir(), "none.log")
	if code := c.Run([]string{"log"}); code != exitNotRunning || !strings.Contains(errOut.String(), "No log yet") {
		t.Fatalf("no log: exit %d %s", code, errOut.String())
	}
}
