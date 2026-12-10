package router

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// testFeedPins are throwaway keys made for these tests; nothing signs with
// them.
var testFeedPins = feedPins{
	url:   "https://apt.ur.io/openwrt",
	usign: "RWRjYlwgH6hpmFTa3PuykmiWlIQvWsJqw9Z97iyN6jjhvdf5wbaXihz9",
	apk:   "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEidQSSP6bjTFDwsBg9eoj1IS/ZkBqdxuxESLWeV2iz6Ki9AWvFjPHMOb00xPOR/4eYSZLUCTWaHji/rBup0V+lQ==",
}

// testApkKeyFile is testFeedPins.apk as its PEM file.
const testApkKeyFile = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEidQSSP6bjTFDwsBg9eoj1IS/ZkBq
dxuxESLWeV2iz6Ki9AWvFjPHMOb00xPOR/4eYSZLUCTWaHji/rBup0V+lQ==
-----END PUBLIC KEY-----
`

const testUsignFingerprint = "63625c201fa86998"

// feedCli is a Cli whose root is a temporary router with opkg or apk.
func feedCli(t *testing.T, packageManager string) (*Cli, *scriptedRunner) {
	t.Helper()
	c, r := settingsCli(t, "config urnetwork 'main'\n")
	touch := func(rel, content string) {
		p := c.path(rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if packageManager == packageManagerApk {
		touch("usr/bin/apk", "")
		touch(apkArchPath, "aarch64_cortex-a53\n")
	} else {
		touch("bin/opkg", "")
		touch(opkgConfPath, "dest root /\nlists_dir ext /var/opkg-lists\noption check_signature\n")
		touch(openwrtReleasePath, "DISTRIB_ID='OpenWrt'\nDISTRIB_RELEASE='24.10.8'\nDISTRIB_ARCH='aarch64_generic'\n")
		// a postinst runs under opkg's lock: a second opkg would fail
		r.on("opkg print-architecture", func(args []string) (string, error) { return "", errors.New("Could not lock /var/lock/opkg.lock") })
	}
	return c, r
}

func readRoot(t *testing.T, c *Cli, rel string) string {
	t.Helper()
	b, err := os.ReadFile(c.path(rel))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return string(b)
}

var cronLinePattern = regexp.MustCompile(`^([0-9]|[1-5][0-9]) ([0-9]|1[0-9]|2[0-3]) \* \* \* /usr/bin/urnetwork update --auto 2>&1 \| /usr/bin/logger -t urnetwork$`)

func TestFeedSetupOpkgAddsTheFeedTheKeyAndTheDailyUpdate(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	os.MkdirAll(c.path("etc/crontabs"), 0o755)
	os.WriteFile(c.path(crontabPath), []byte("0 3 * * * /usr/bin/someone-else\n"), 0o600)
	if code := c.Run([]string{"feed", "setup"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	if got := readRoot(t, c, opkgFeedConfPath); got != "src/gz urnetwork https://apt.ur.io/openwrt/opkg/aarch64_generic\n" {
		t.Fatalf("feed %q", got)
	}
	if got := readRoot(t, c, opkgKeysPath+"/"+testUsignFingerprint); got != "untrusted comment: urnetwork openwrt feed\n"+testFeedPins.usign+"\n" {
		t.Fatalf("key %q", got)
	}
	lines := strings.Split(strings.TrimSpace(readRoot(t, c, crontabPath)), "\n")
	if len(lines) != 2 || lines[0] != "0 3 * * * /usr/bin/someone-else" || !cronLinePattern.MatchString(lines[1]) {
		t.Fatalf("crontab %q", lines)
	}
	if fi, _ := os.Stat(c.path(crontabPath)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("crontab mode %v", fi.Mode())
	}
	if !strings.Contains(r.log(), "/etc/init.d/cron restart") {
		t.Fatalf("cron did not restart:\n%s", r.log())
	}
	// a second run (an upgrade's postinst) changes nothing and keeps the time
	before := readRoot(t, c, crontabPath)
	r.commands = nil
	if code := c.Run([]string{"feed", "setup"}); code != exitOk {
		t.Fatalf("exit %d", code)
	}
	if readRoot(t, c, crontabPath) != before || strings.Contains(r.log(), "cron restart") {
		t.Fatalf("second setup changed the crontab or restarted cron:\n%s", r.log())
	}
}

func TestFeedSetupApk(t *testing.T) {
	c, _ := feedCli(t, packageManagerApk)
	if code := c.Run([]string{"feed", "setup"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	if got := readRoot(t, c, apkRepositoryPath); got != "https://apt.ur.io/openwrt/apk/aarch64_cortex-a53/packages.adb\n" {
		t.Fatalf("repository %q", got)
	}
	if got := readRoot(t, c, apkKeyPath); got != testApkKeyFile {
		t.Fatalf("key %q", got)
	}
	if !cronLinePattern.MatchString(strings.TrimSpace(readRoot(t, c, crontabPath))) {
		t.Fatalf("crontab %q", readRoot(t, c, crontabPath))
	}
}

// Before the owner makes the feed keys a build names none: it sets up the
// daily job but no feed, and leaves a feed the installer added alone.
func TestFeedSetupWithoutKeysAddsNoFeed(t *testing.T) {
	c, _ := feedCli(t, packageManagerOpkg)
	c.Feed = feedPins{url: testFeedPins.url}
	if code := c.Run([]string{"feed", "setup"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	if c.exists(opkgFeedConfPath) || c.exists(opkgKeysPath) {
		t.Fatal("a feed without keys")
	}
	if !cronLinePattern.MatchString(strings.TrimSpace(readRoot(t, c, crontabPath))) {
		t.Fatal("no daily job")
	}
}

func TestFeedRemoveTakesAwayOnlyItsOwn(t *testing.T) {
	for _, pm := range []string{packageManagerOpkg, packageManagerApk} {
		c, _ := feedCli(t, pm)
		if code := c.Run([]string{"feed", "setup"}); code != exitOk {
			t.Fatalf("%s: setup exit %d", pm, code)
		}
		crontab := readRoot(t, c, crontabPath)
		os.WriteFile(c.path(crontabPath), []byte("5 4 * * * /usr/bin/someone-else\n"+crontab), 0o600)
		os.MkdirAll(c.path(opkgKeysPath), 0o755)
		if err := os.WriteFile(c.path("etc/opkg/keys/d310c6f2833e97f7"), []byte("the distribution's key\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := c.Run([]string{"feed", "remove"}); code != exitOk {
			t.Fatalf("%s: remove exit %d %s", pm, code, c.Stderr)
		}
		for _, rel := range []string{opkgFeedConfPath, apkRepositoryPath, apkKeyPath, opkgKeysPath + "/" + testUsignFingerprint} {
			if c.exists(rel) {
				t.Errorf("%s: %s survived", pm, rel)
			}
		}
		if got := readRoot(t, c, crontabPath); got != "5 4 * * * /usr/bin/someone-else\n" {
			t.Errorf("%s: crontab %q", pm, got)
		}
		if !c.exists("etc/opkg/keys/d310c6f2833e97f7") {
			t.Errorf("%s: removed the distribution's key", pm)
		}
	}
}

// opkgUpdate fakes opkg for update: the feed-only `opkg update` keeps the
// feed's list when the signature verifies (accept), as opkg does; upgrade
// moves the installed version to newer, or fails with upgradeErr.
type fakeOpkg struct {
	c          *Cli
	accept     bool
	installed  string
	newer      string
	upgradeErr error
	fullUpdate bool
}

func (self *fakeOpkg) install(r *scriptedRunner) {
	list := self.c.path("var/opkg-lists/urnetwork")
	r.on("env OPKG_CONF_DIR=", func(args []string) (string, error) {
		conf, err := os.ReadFile(filepath.Join(strings.TrimPrefix(args[0], "OPKG_CONF_DIR="), "urnetwork.conf"))
		if err != nil || !strings.HasPrefix(string(conf), "src/gz urnetwork ") {
			return "", fmt.Errorf("feed-only opkg without the feed: %v", err)
		}
		switch strings.Join(args[4:], " ") {
		case "update":
			os.MkdirAll(filepath.Dir(list), 0o755)
			if self.accept {
				os.WriteFile(list, []byte("Package: urnetwork\n"), 0o644)
			} else {
				os.Remove(list)
			}
			return "", nil
		case "upgrade urnetwork":
			if self.upgradeErr != nil {
				return "", self.upgradeErr
			}
			self.installed = self.newer
		}
		return "", nil
	})
	r.on("opkg update", func(args []string) (string, error) { self.fullUpdate = true; return "", nil })
	r.on("opkg upgrade urnetwork", func(args []string) (string, error) { self.installed = self.newer; return "", nil })
	r.on("opkg list-installed urnetwork", func(args []string) (string, error) {
		return "urnetwork - " + self.installed + "\n", nil
	})
}

func TestUpdateOpkgUpgradesOnlyFromTheFeed(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	c.Run([]string{"feed", "setup"})
	opkg := &fakeOpkg{c: c, accept: true, installed: "2026.12.1-1100000000", newer: "2026.12.2-1100900000"}
	opkg.install(r)
	r.commands = nil
	if code := c.Run([]string{"update", "--auto"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	log := r.log()
	if !regexp.MustCompile(`(?m)^env OPKG_CONF_DIR=\S+ opkg -f /etc/opkg.conf update$`).MatchString(log) ||
		!regexp.MustCompile(`(?m)^env OPKG_CONF_DIR=\S+ opkg -f /etc/opkg.conf upgrade urnetwork$`).MatchString(log) ||
		opkg.fullUpdate {
		t.Fatalf("commands:\n%s", log)
	}
	if out := c.Stdout.(fmt.Stringer).String(); !strings.Contains(out, "Updated URnetwork from 2026.12.1-1100000000 to 2026.12.2-1100900000.") {
		t.Fatal(out)
	}
}

// opkg exits 0 after deleting a list whose signature does not verify, so
// the update checks for the list and upgrades nothing without it.
func TestUpdateOpkgRefusesAFeedWhoseSignatureFails(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	c.Run([]string{"feed", "setup"})
	opkg := &fakeOpkg{c: c, accept: false, installed: "2026.12.1-1100000000", newer: "2026.12.2-1100900000"}
	opkg.install(r)
	if code := c.Run([]string{"update"}); code != exitFailed {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(r.log(), "upgrade") || opkg.installed != "2026.12.1-1100000000" {
		t.Fatalf("upgraded from an unverified feed:\n%s", r.log())
	}
	if !strings.Contains(c.Stderr.(fmt.Stringer).String(), "signature did not verify") {
		t.Fatal(c.Stderr)
	}
}

// A new version that needs a package not installed yet: the feed-only
// upgrade cannot resolve it, so every feed is read and the upgrade runs again.
func TestUpdateOpkgReadsEveryFeedForANewDependency(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	c.Run([]string{"feed", "setup"})
	opkg := &fakeOpkg{c: c, accept: true, installed: "2026.12.1-1100000000", newer: "2026.12.2-1100900000",
		upgradeErr: errors.New("cannot find dependency kmod-new")}
	opkg.install(r)
	if code := c.Run([]string{"update"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	if !opkg.fullUpdate || opkg.installed != "2026.12.2-1100900000" {
		t.Fatalf("full update %v, installed %s:\n%s", opkg.fullUpdate, opkg.installed, r.log())
	}
}

func TestUpdateAutoDoesNothingWhenOff(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	os.WriteFile(c.ConfigPath, []byte("config urnetwork 'main'\n\toption auto_update '0'\n"), 0o644)
	if code := c.Run([]string{"update", "--auto"}); code != exitOk {
		t.Fatalf("exit %d", code)
	}
	if r.log() != "" || !strings.Contains(c.Stdout.(fmt.Stringer).String(), "Automatic updates are off") {
		t.Fatalf("%s\n%s", r.log(), c.Stdout)
	}
	// by hand it still updates
	opkg := &fakeOpkg{c: c, accept: true, installed: "2026.12.1-1100000000", newer: "2026.12.1-1100000000"}
	c.Run([]string{"feed", "setup"})
	opkg.install(r)
	if code := c.Run([]string{"update"}); code != exitOk || !strings.Contains(c.Stdout.(fmt.Stringer).String(), "is the newest in the feed") {
		t.Fatalf("exit %d %s %s", code, c.Stdout, c.Stderr)
	}
}

func TestUpdateWithoutTheFeedSaysHowToAddIt(t *testing.T) {
	c, r := feedCli(t, packageManagerApk)
	if code := c.Run([]string{"update"}); code != exitFailed || !strings.Contains(c.Stderr.(fmt.Stringer).String(), "https://ur.io/install/openwrt.sh") {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	if strings.Contains(r.log(), "apk") {
		t.Fatalf("ran apk without a feed:\n%s", r.log())
	}
}

// fakeApk answers apk for update: policy lists the feed's index only when the
// index verified (trusted), as apk does.
type fakeApk struct {
	index      string
	trusted    bool
	installed  string
	newer      string
	upgradeErr error
	fullUpdate bool
}

func (self *fakeApk) install(r *scriptedRunner) {
	feedOnly := "apk --repositories-file /dev/null --repository " + self.index + " "
	r.on(feedOnly+"policy urnetwork", func(args []string) (string, error) {
		if !self.trusted {
			return "urnetwork policy:\n  " + self.installed + ":\n    lib/apk/db/installed\n", nil
		}
		return "urnetwork policy:\n  " + self.newer + ":\n    " + self.index + "\n", nil
	})
	r.on(feedOnly+"upgrade urnetwork", func(args []string) (string, error) {
		if self.upgradeErr != nil {
			return "", self.upgradeErr
		}
		self.installed = self.newer
		return "", nil
	})
	r.on("apk update", func(args []string) (string, error) { self.fullUpdate = true; return "", nil })
	r.on("apk upgrade urnetwork", func(args []string) (string, error) { self.installed = self.newer; return "", nil })
	r.on("apk list --installed urnetwork", func(args []string) (string, error) {
		return "urnetwork-" + self.installed + " aarch64_cortex-a53 {urnetwork} (MPL-2.0) [installed]\n", nil
	})
}

func TestUpdateApkUpgradesOnlyFromTheFeed(t *testing.T) {
	c, r := feedCli(t, packageManagerApk)
	c.Run([]string{"feed", "setup"})
	apk := &fakeApk{index: testFeedPins.apkIndexUrl("aarch64_cortex-a53"), trusted: true, installed: "2026.12.1-r1100000000", newer: "2026.12.2-r1100900000"}
	apk.install(r)
	r.commands = nil
	if code := c.Run([]string{"update", "--auto"}); code != exitOk {
		t.Fatalf("exit %d %s", code, c.Stderr)
	}
	feedOnly := "apk --repositories-file /dev/null --repository " + apk.index
	if log := r.log(); !strings.Contains(log, feedOnly+" update\n") || !strings.Contains(log, feedOnly+" upgrade urnetwork") || apk.fullUpdate {
		t.Fatalf("commands:\n%s", log)
	}
	if out := c.Stdout.(fmt.Stringer).String(); !strings.Contains(out, "to 2026.12.2-r1100900000") {
		t.Fatal(out)
	}
}

// apk only warns about an index whose signature does not verify; nothing
// from it may be installed.
func TestUpdateApkRefusesAnUntrustedIndex(t *testing.T) {
	c, r := feedCli(t, packageManagerApk)
	c.Run([]string{"feed", "setup"})
	apk := &fakeApk{index: testFeedPins.apkIndexUrl("aarch64_cortex-a53"), trusted: false, installed: "2026.12.1-r1100000000", newer: "2026.12.2-r1100900000"}
	apk.install(r)
	if code := c.Run([]string{"update"}); code != exitFailed || strings.Contains(r.log(), "upgrade") {
		t.Fatalf("exit %d:\n%s", code, r.log())
	}
	if !strings.Contains(c.Stderr.(fmt.Stringer).String(), "signature did not verify") {
		t.Fatal(c.Stderr)
	}
}

func TestUpdateApkReadsEveryFeedForANewDependency(t *testing.T) {
	c, r := feedCli(t, packageManagerApk)
	c.Run([]string{"feed", "setup"})
	apk := &fakeApk{index: testFeedPins.apkIndexUrl("aarch64_cortex-a53"), trusted: true, installed: "2026.12.1-r1100000000", newer: "2026.12.2-r1100900000",
		upgradeErr: errors.New("unable to select packages")}
	apk.install(r)
	if code := c.Run([]string{"update"}); code != exitOk || !apk.fullUpdate || apk.installed != apk.newer {
		t.Fatalf("exit %d, full update %v:\n%s", code, apk.fullUpdate, r.log())
	}
}

func TestUpdateRunsOneAtATime(t *testing.T) {
	c, r := feedCli(t, packageManagerApk)
	c.Run([]string{"feed", "setup"})
	unlock, err := c.lockUpdate()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	r.commands = nil
	if code := c.Run([]string{"update"}); code != exitFailed || !strings.Contains(c.Stderr.(fmt.Stringer).String(), "another update is running") || r.log() != "" {
		t.Fatalf("exit %d %s\n%s", code, c.Stderr, r.log())
	}
}

// Without DISTRIB_ARCH, opkg's own list decides: its highest priority.
func TestPackageArchPrefersTheHighestPriority(t *testing.T) {
	c, r := feedCli(t, packageManagerOpkg)
	os.Remove(c.path(openwrtReleasePath))
	r.rules = nil
	r.on("opkg print-architecture", func(args []string) (string, error) {
		return "arch all 1\narch noarch 1\narch mipsel_24kc 10\narch mipsel_mips32 5\n", nil
	})
	if arch, err := c.packageArch(packageManagerOpkg); err != nil || arch != "mipsel_24kc" {
		t.Fatalf("%q %v", arch, err)
	}
}

// install.sh carries the same feed and keys as this package: the installer
// adds them, and the package then keeps them.
func TestInstallerPinsTheFeed(t *testing.T) {
	script := readSource(t, "../install.sh")
	pins := installerPins(t, script)
	if pins["feed_base"] != feedUrl || pins["usign_key"] != feedUsignPublicKey || pins["apk_key"] != feedApkPublicKey {
		t.Fatalf("install.sh pins %q, the package %q %q %q", pins, feedUrl, feedUsignPublicKey, feedApkPublicKey)
	}
	if (feedUsignPublicKey == "") != (feedApkPublicKey == "") {
		t.Fatal("one feed key is pinned without the other")
	}
	if defaultFeedPins().pinned() {
		if _, err := defaultFeedPins().usignFingerprint(); err != nil {
			t.Fatal(err)
		}
		if _, err := defaultFeedPins().apkKeyFile(); err != nil {
			t.Fatal(err)
		}
	}
}

// installerPins reads install.sh's three pin lines: name='value' (the apk
// key spans lines inside its quotes).
func installerPins(t *testing.T, script string) map[string]string {
	t.Helper()
	pins := map[string]string{}
	for _, name := range []string{"feed_base", "usign_key", "apk_key"} {
		m := regexp.MustCompile(`(?ms)^\t` + name + `='([^']*)'$`).FindStringSubmatch(script)
		if m == nil {
			t.Fatalf("install.sh has no line %s='...'", name)
		}
		pins[name] = m[1]
	}
	return pins
}

func TestFeedPinsParse(t *testing.T) {
	if fp, err := testFeedPins.usignFingerprint(); err != nil || fp != testUsignFingerprint {
		t.Fatalf("%q %v", fp, err)
	}
	if pem, err := testFeedPins.apkKeyFile(); err != nil || pem != testApkKeyFile {
		t.Fatalf("%q %v", pem, err)
	}
	for _, bad := range []feedPins{
		{usign: "not base64", apk: "x"},
		{usign: "RWQ=", apk: "RWQ="},
		// an Ed25519 key is not an apk key
		{usign: "RWQ=", apk: "MCowBQYDK2VwAyEAGb9ECWmEzf6FQbrBZ9w7lshQhqowtrbLDFw4rXAxZuE="},
	} {
		if _, err := bad.usignFingerprint(); err == nil {
			t.Errorf("accepted usign key %q", bad.usign)
		}
		if _, err := bad.apkKeyFile(); err == nil {
			t.Errorf("accepted apk key %q", bad.apk)
		}
	}
}

// The installer writes the apk key's PEM with awk, 64 characters a line; the
// package writes the same bytes, so neither rewrites the other's file.
func TestApkKeyFileMatchesTheInstallers(t *testing.T) {
	script := readSource(t, "../install.sh")
	if !strings.Contains(script, `awk '{ for (i = 1; i <= length($0); i += 64) print substr($0, i, 64) }'`) {
		t.Fatal("install.sh no longer wraps the apk key at 64 characters")
	}
	var lines []string
	for i := 0; i < len(testFeedPins.apk); i += 64 {
		lines = append(lines, testFeedPins.apk[i:min(i+64, len(testFeedPins.apk))])
	}
	installers := "-----BEGIN PUBLIC KEY-----\n" + strings.Join(lines, "\n") + "\n-----END PUBLIC KEY-----\n"
	if pem, _ := testFeedPins.apkKeyFile(); pem != installers {
		t.Fatalf("package %q, installer %q", pem, installers)
	}
}
