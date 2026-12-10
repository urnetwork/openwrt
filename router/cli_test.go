package router

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
