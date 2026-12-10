package router

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The signed URnetwork package feed for OpenWrt, from which the router updates
// itself the way OpenWrt updates its own packages. The release program
// (factury release, channel openwrt) publishes each release there, signed:
//
//	<feedUrl>/opkg/<arch>/              Packages, Packages.gz, Packages.sig
//	                                    (usign) and the .ipk files, for opkg
//	                                    (OpenWrt 24.10 and older)
//	<feedUrl>/apk/<arch>/packages.adb   the signed apk v3 index, beside the
//	                                    .apk files (OpenWrt 25.12, snapshots)
//
// The package manager checks the signature against the key installed here
// and each package against the signed index, as it does for OpenWrt's own
// feeds. The installer (install.sh, served at https://ur.io/install/openwrt.sh)
// adds the feed and its key; so does the package itself after every install
// or upgrade (`urnetwork feed setup`, from the postinst), and its removal takes
// them away again (`urnetwork feed remove`, from the prerm). Both run as the
// package's scripts, not as package files, so the installer's copy and the
// package's never clash.
//
// A daily job in root's crontab runs `urnetwork update --auto`, which
// upgrades only this package, and only from this feed, unless the UCI option
// auto_update is 0 (`urnetwork set auto-update off`).
//
// The feed's URL and its two public keys are pins: install.sh carries the
// same values (TestInstallerPinsTheFeed), and the release program publishes
// only when both repositories' pins name its signing keys. The keys are the
// ones the owner made on 2026-12-10 (factury release: go run . openwrt keygen;
// the usign key number is 5a1dfeaff3e88743); with empty keys the package sets
// up no feed and the installer refuses. Release builds take the pins as
// written here; the installer's end-to-end test builds its packages with
// -ldflags -X to point them at its own feed and keys.
var (
	// feedUrl is the feed's base URL.
	feedUrl = "https://apt.ur.io/openwrt"
	// feedUsignPublicKey is the opkg feed key: the base64 line of a usign
	// public key file ("Ed", the 8-byte key number, the 32-byte Ed25519 key).
	feedUsignPublicKey = "RWRaHf6v8+iHQ+2ZSY24hHk37lOJ0c3OP/hgeQA8GDnHL4y1plXBYdQa"
	// feedApkPublicKey is the apk feed key: an ECDSA P-256 public key, the
	// base64 of its DER (SubjectPublicKeyInfo), the body of its PEM file.
	feedApkPublicKey = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEAQCBQLK5drIwhyQ9orpyu3PPr3LFLFWklf+ehv3IzUA1FMdk2vBsCPqsDtif71TPiTri5rQTJ+pVj60wdSHLxQ=="
)

// usignKeyComment is the comment line of the usign key file this package and
// the installer write (usign does not sign it). feed remove takes away every
// key file that starts with it.
const usignKeyComment = "untrusted comment: urnetwork openwrt feed"

// Package managers.
const (
	packageManagerApk  = "apk"
	packageManagerOpkg = "opkg"
)

// The files the feed setup writes, relative to the root.
const (
	opkgFeedConfPath   = "etc/opkg/urnetwork.conf"
	opkgKeysPath       = "etc/opkg/keys"
	opkgConfPath       = "etc/opkg.conf"
	apkRepositoryPath  = "etc/apk/repositories.d/urnetwork.list"
	apkKeyPath         = "etc/apk/keys/urnetwork.pem"
	apkArchPath        = "etc/apk/arch"
	openwrtReleasePath = "etc/openwrt_release"
	crontabPath        = "etc/crontabs/root"
	updateLockPath     = "var/lock/urnetwork-update.lock"
)

// updateCronCommand is the daily job's command; a crontab line holding it is
// this package's.
const updateCronCommand = "/usr/bin/urnetwork update --auto"

// feedPins are the feed's URL and keys in use; tests swap them.
type feedPins struct {
	url   string
	usign string
	apk   string
}

func defaultFeedPins() feedPins {
	return feedPins{url: feedUrl, usign: feedUsignPublicKey, apk: feedApkPublicKey}
}

// pinned reports whether both keys are set.
func (self feedPins) pinned() bool {
	return strings.TrimSpace(self.usign) != "" && strings.TrimSpace(self.apk) != ""
}

// usignFingerprint is the key number usign names the key file by: bytes 2
// to 10 of the key, in hex.
func (self feedPins) usignFingerprint() (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(self.usign))
	if err != nil || len(b) != 42 || string(b[:2]) != "Ed" {
		return "", errors.New("the feed's usign key is not a usign public key")
	}
	return hex.EncodeToString(b[2:10]), nil
}

// usignKeyFile is the key file opkg-key would install.
func (self feedPins) usignKeyFile() string {
	return usignKeyComment + "\n" + strings.TrimSpace(self.usign) + "\n"
}

// apkKeyFile is the PEM file apk reads from /etc/apk/keys: 64 characters a
// line, as install.sh writes it.
func (self feedPins) apkKeyFile() (string, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(self.apk))
	if err != nil {
		return "", errors.New("the feed's apk key is not base64")
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", fmt.Errorf("the feed's apk key: %w", err)
	}
	if k, ok := key.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P256() {
		return "", errors.New("the feed's apk key is not an ECDSA P-256 key")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// opkgFeedLine is the feed's line in /etc/opkg/urnetwork.conf.
func (self feedPins) opkgFeedLine(arch string) string {
	return "src/gz urnetwork " + self.url + "/opkg/" + arch
}

// apkIndexUrl is the feed's line in /etc/apk/repositories.d/urnetwork.list.
func (self feedPins) apkIndexUrl(arch string) string {
	return self.url + "/apk/" + arch + "/packages.adb"
}

// path is a system file under the root.
func (self *Cli) path(rel string) string {
	return filepath.Join(self.Root, filepath.FromSlash(rel))
}

func (self *Cli) exists(rel string) bool {
	_, err := os.Stat(self.path(rel))
	return err == nil
}

// packageManager is the router's: apk on OpenWrt 25.12 and later, opkg
// before.
func (self *Cli) packageManager() (string, error) {
	switch {
	case self.exists("usr/bin/apk"):
		return packageManagerApk, nil
	case self.exists("bin/opkg"), self.exists("usr/bin/opkg"):
		return packageManagerOpkg, nil
	}
	return "", errors.New("this router has neither apk nor opkg")
}

// packageArch is the router's package architecture, the one its packages
// are built for: /etc/apk/arch with apk; with opkg, DISTRIB_ARCH of
// /etc/openwrt_release, which the image's build writes from the same setting.
// Only without it does it ask opkg (print-architecture, the highest priority
// but all and noarch): a postinst runs under opkg's lock, where a second opkg
// cannot start.
func (self *Cli) packageArch(packageManager string) (string, error) {
	if packageManager == packageManagerApk {
		b, err := os.ReadFile(self.path(apkArchPath))
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if arch := strings.TrimSpace(line); arch != "" {
				return arch, nil
			}
		}
		return "", fmt.Errorf("/%s is empty", apkArchPath)
	}
	if b, err := os.ReadFile(self.path(openwrtReleasePath)); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "DISTRIB_ARCH="); ok {
				if arch := strings.Trim(value, "'\""); arch != "" {
					return arch, nil
				}
			}
		}
	}
	out, err := self.Runner.Run("opkg", []string{"print-architecture"}, "")
	if err != nil {
		return "", err
	}
	arch, best := "", -1
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "arch" || fields[1] == "all" || fields[1] == "noarch" {
			continue
		}
		priority := 0
		fmt.Sscan(fields[2], &priority)
		if priority >= best {
			arch, best = fields[1], priority
		}
	}
	if arch == "" {
		return "", errors.New("opkg print-architecture names no architecture")
	}
	return arch, nil
}

// writeIfChanged writes a system file with mode unless it already holds
// content, and reports whether it wrote.
func (self *Cli) writeIfChanged(rel, content string, mode os.FileMode) (bool, error) {
	p := self.path(rel)
	if b, err := os.ReadFile(p); err == nil && string(b) == content {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return false, err
	}
	tmp := p + ".urnetwork-tmp"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return false, err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, p)
}

// removeIfExists removes a system file and reports whether it was there.
func (self *Cli) removeIfExists(rel string) (bool, error) {
	err := os.Remove(self.path(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// feedSetup adds the feed and its key for this router's package manager
// (when the keys are pinned) and the daily update job. The package's postinst
// runs it after every install and upgrade; it changes only what differs.
func (self *Cli) feedSetup() int {
	keys := self.Feed
	packageManager, err := self.packageManager()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	if keys.pinned() {
		arch, err := self.packageArch(packageManager)
		if err != nil {
			fmt.Fprintf(self.Stderr, "The package feed is not set up: %v\n", err)
			return exitFailed
		}
		if err := self.writeFeed(packageManager, arch, keys); err != nil {
			fmt.Fprintf(self.Stderr, "The package feed is not set up: %v\n", err)
			return exitFailed
		}
		fmt.Fprintf(self.Stdout, "The URnetwork package feed for %s (%s) is set up.\n", arch, packageManager)
	} else {
		fmt.Fprintln(self.Stdout, "This build names no feed key, so the package feed is left as it is.")
	}
	changed, err := self.setCronLine(true)
	if err != nil {
		fmt.Fprintf(self.Stderr, "The daily update is not set up: %v\n", err)
		return exitFailed
	}
	if changed {
		self.restartCron()
	}
	return exitOk
}

func (self *Cli) writeFeed(packageManager, arch string, keys feedPins) error {
	switch packageManager {
	case packageManagerOpkg:
		fingerprint, err := keys.usignFingerprint()
		if err != nil {
			return err
		}
		if _, err := self.writeIfChanged(opkgKeysPath+"/"+fingerprint, keys.usignKeyFile(), 0o644); err != nil {
			return err
		}
		_, err = self.writeIfChanged(opkgFeedConfPath, keys.opkgFeedLine(arch)+"\n", 0o644)
		return err
	case packageManagerApk:
		keyFile, err := keys.apkKeyFile()
		if err != nil {
			return err
		}
		if _, err := self.writeIfChanged(apkKeyPath, keyFile, 0o644); err != nil {
			return err
		}
		_, err = self.writeIfChanged(apkRepositoryPath, keys.apkIndexUrl(arch)+"\n", 0o644)
		return err
	}
	return fmt.Errorf("unknown package manager %q", packageManager)
}

// feedRemove takes away what feedSetup and the installer added: the feed,
// its key and the daily job. The package's prerm runs it on removal (opkg and
// apk run no prerm of the old package on an upgrade).
func (self *Cli) feedRemove() int {
	failed := false
	note := func(err error) {
		if err != nil {
			fmt.Fprintln(self.Stderr, err)
			failed = true
		}
	}
	for _, rel := range []string{opkgFeedConfPath, apkRepositoryPath, apkKeyPath} {
		_, err := self.removeIfExists(rel)
		note(err)
	}
	// the pinned key, and any other key file of this feed (an earlier key,
	// or one the installer added for a build that pins none)
	if fingerprint, err := self.Feed.usignFingerprint(); err == nil {
		_, err := self.removeIfExists(opkgKeysPath + "/" + fingerprint)
		note(err)
	}
	if entries, err := os.ReadDir(self.path(opkgKeysPath)); err == nil {
		for _, entry := range entries {
			rel := opkgKeysPath + "/" + entry.Name()
			if b, err := os.ReadFile(self.path(rel)); err == nil && strings.HasPrefix(string(b), usignKeyComment+"\n") {
				_, err := self.removeIfExists(rel)
				note(err)
			}
		}
	}
	changed, err := self.setCronLine(false)
	note(err)
	if changed {
		self.restartCron()
	}
	if failed {
		return exitFailed
	}
	fmt.Fprintln(self.Stdout, "Removed the URnetwork package feed, its key and the daily update.")
	return exitOk
}

// setCronLine adds (want) or removes the daily update line in root's
// crontab, and reports whether the file changed. A new line gets a random
// minute and hour, so routers do not all ask the feed at once; an existing
// one keeps its time.
func (self *Cli) setCronLine(want bool) (bool, error) {
	b, err := os.ReadFile(self.path(crontabPath))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	var kept []string
	has := false
	scanner := bufio.NewScanner(bytes.NewReader(b))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, updateCronCommand) {
			if want && !has {
				has = true
				kept = append(kept, line)
			}
			continue
		}
		kept = append(kept, line)
	}
	if want && !has {
		kept = append(kept, fmt.Sprintf("%d %d * * * %s 2>&1 | /usr/bin/logger -t urnetwork", rand.IntN(60), rand.IntN(24), updateCronCommand))
	}
	content := ""
	if len(kept) > 0 {
		content = strings.Join(kept, "\n") + "\n"
	}
	if content == string(b) {
		return false, nil
	}
	if !want && content == "" && errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return self.writeIfChanged(crontabPath, content, 0o600)
}

// restartCron has crond read the crontab again (and starts it: OpenWrt's
// cron service runs only while a crontab exists).
func (self *Cli) restartCron() {
	if _, err := self.Runner.Run("/etc/init.d/cron", []string{"restart"}, ""); err != nil {
		fmt.Fprintf(self.Stdout, "cron did not restart (%v); the daily update starts with the next boot.\n", err)
	}
}

// update upgrades the urnetwork package from the feed and only from it: the
// package manager reads only the URnetwork feed's index, checks its
// signature, and upgrades only urnetwork. When the new version needs a
// package that is not installed yet, it reads every feed and tries again.
// auto is the daily job, which does nothing while auto_update is off.
func (self *Cli) update(auto bool) int {
	cfg, err := self.config()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	if auto && !cfg.AutoUpdate {
		fmt.Fprintln(self.Stdout, "Automatic updates are off (urnetwork set auto-update on).")
		return exitOk
	}
	unlock, err := self.lockUpdate()
	if err != nil {
		fmt.Fprintf(self.Stderr, "Not updated: %v\n", err)
		return exitFailed
	}
	defer unlock()
	packageManager, err := self.packageManager()
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	if packageManager == packageManagerApk {
		return self.updateApk()
	}
	return self.updateOpkg()
}

// lockUpdate keeps two updates from running at once.
func (self *Cli) lockUpdate() (func(), error) {
	p := self.path(updateLockPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another update is running")
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// noFeed explains a router without the feed.
func (self *Cli) noFeed(file string) int {
	fmt.Fprintf(self.Stderr, "No URnetwork package feed is set up (/%s), so there is nothing to update from.\n"+
		"Add it with the installer: wget -qO- https://ur.io/install/openwrt.sh | sh\n", file)
	return exitFailed
}

func (self *Cli) updateOpkg() int {
	b, err := os.ReadFile(self.path(opkgFeedConfPath))
	if err != nil || !strings.Contains(string(b), "src/gz urnetwork ") {
		return self.noFeed(opkgFeedConfPath)
	}
	// only the URnetwork feed: opkg reads /etc/opkg.conf (no feeds) and the
	// *.conf files of OPKG_CONF_DIR, which holds only this one
	confDir, err := os.MkdirTemp("", "urnetwork-opkg-")
	if err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	defer os.RemoveAll(confDir)
	if err := os.WriteFile(filepath.Join(confDir, "urnetwork.conf"), b, 0o644); err != nil {
		fmt.Fprintln(self.Stderr, err)
		return exitFailed
	}
	feedOnly := func(args ...string) []string {
		return append([]string{"OPKG_CONF_DIR=" + confDir, "opkg", "-f", "/" + opkgConfPath}, args...)
	}
	before := self.installedVersion(packageManagerOpkg)
	if _, err := self.Runner.Run("env", feedOnly("update"), ""); err != nil {
		fmt.Fprintf(self.Stderr, "Not updated: opkg could not read the URnetwork feed: %v\n", err)
		return exitFailed
	}
	// opkg deletes a list whose signature does not verify, and still exits 0
	if !self.opkgListAccepted() {
		fmt.Fprintln(self.Stderr, "Not updated: the URnetwork feed's signature did not verify, so opkg refused its index.")
		return exitFailed
	}
	if _, err := self.Runner.Run("env", feedOnly("upgrade", "urnetwork"), ""); err != nil {
		// a new dependency: read every feed and try once more
		if _, err := self.Runner.Run("opkg", []string{"update"}, ""); err != nil {
			fmt.Fprintf(self.Stdout, "opkg update reported a problem (%v); trying the upgrade anyway.\n", err)
		}
		if !self.opkgListAccepted() {
			fmt.Fprintln(self.Stderr, "Not updated: the URnetwork feed's signature did not verify, so opkg refused its index.")
			return exitFailed
		}
		if _, err := self.Runner.Run("opkg", []string{"upgrade", "urnetwork"}, ""); err != nil {
			fmt.Fprintf(self.Stderr, "Not updated: %v\n", err)
			return exitFailed
		}
	}
	return self.reportUpdate(before, self.installedVersion(packageManagerOpkg))
}

// opkgListAccepted reports whether opkg kept the URnetwork feed's index: it
// removes a list whose signature does not verify.
func (self *Cli) opkgListAccepted() bool {
	listsDir := "/var/opkg-lists"
	if b, err := os.ReadFile(self.path(opkgConfPath)); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == "lists_dir" {
				listsDir = fields[2]
			}
		}
	}
	info, err := os.Stat(self.path(strings.TrimPrefix(listsDir, "/") + "/urnetwork"))
	return err == nil && 0 < info.Size()
}

func (self *Cli) updateApk() int {
	b, err := os.ReadFile(self.path(apkRepositoryPath))
	index := ""
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			index = line
			break
		}
	}
	if err != nil || index == "" {
		return self.noFeed(apkRepositoryPath)
	}
	feedOnly := func(args ...string) []string {
		return append([]string{"--repositories-file", "/dev/null", "--repository", index}, args...)
	}
	before := self.installedVersion(packageManagerApk)
	if _, err := self.Runner.Run("apk", feedOnly("update"), ""); err != nil {
		fmt.Fprintf(self.Stderr, "Not updated: apk could not read the URnetwork feed: %v\n", err)
		return exitFailed
	}
	// apk only warns about an index whose signature does not verify; a
	// package it offers from the feed's index proves the index verified
	if !self.apkIndexOffers(index, feedOnly) {
		fmt.Fprintln(self.Stderr, "Not updated: the URnetwork feed's signature did not verify, so apk refused its index.")
		return exitFailed
	}
	if _, err := self.Runner.Run("apk", feedOnly("upgrade", "urnetwork"), ""); err != nil {
		// a new dependency: read every feed and try once more
		if _, err := self.Runner.Run("apk", []string{"update"}, ""); err != nil {
			fmt.Fprintf(self.Stdout, "apk update reported a problem (%v); trying the upgrade anyway.\n", err)
		}
		if _, err := self.Runner.Run("apk", []string{"upgrade", "urnetwork"}, ""); err != nil {
			fmt.Fprintf(self.Stderr, "Not updated: %v\n", err)
			return exitFailed
		}
	}
	return self.reportUpdate(before, self.installedVersion(packageManagerApk))
}

// apkIndexOffers reports whether apk lists urnetwork from the feed's index.
func (self *Cli) apkIndexOffers(index string, feedOnly func(args ...string) []string) bool {
	out, err := self.Runner.Run("apk", feedOnly("policy", "urnetwork"), "")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == index {
			return true
		}
	}
	return false
}

// installedVersion is the package manager's version of the installed
// urnetwork package, "" when it cannot tell.
func (self *Cli) installedVersion(packageManager string) string {
	if packageManager == packageManagerApk {
		out, err := self.Runner.Run("apk", []string{"list", "--installed", "urnetwork"}, "")
		if err != nil {
			return ""
		}
		for _, line := range strings.Split(out, "\n") {
			if name, _, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.HasPrefix(name, "urnetwork-") {
				return strings.TrimPrefix(name, "urnetwork-")
			}
		}
		return ""
	}
	out, err := self.Runner.Run("opkg", []string{"list-installed", "urnetwork"}, "")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if name, version, ok := strings.Cut(strings.TrimSpace(line), " - "); ok && name == "urnetwork" {
			return strings.TrimSpace(version)
		}
	}
	return ""
}

func (self *Cli) reportUpdate(before, after string) int {
	switch {
	case after == "":
		fmt.Fprintln(self.Stderr, "Not updated: the package manager shows no urnetwork package now.")
		return exitFailed
	case before == after:
		fmt.Fprintf(self.Stdout, "URnetwork %s is the newest in the feed.\n", after)
	default:
		fmt.Fprintf(self.Stdout, "Updated URnetwork from %s to %s.\n", firstNonEmpty(before, "(none)"), after)
	}
	return exitOk
}
