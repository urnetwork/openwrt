package router

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The daemon's own log. procd hands the daemon's stderr to logd, whose ring
// buffer is 64 KiB by default and shared by every service: on a router with
// a busy DNS forwarder it turns over in seconds, and the line saying why the
// daemon is not working is gone before anyone runs logread. So the daemon
// also writes its own lines (not the sdk's, which can be many a second) to a
// small file in RAM, which `urnetwork log` prints. The file is capped: past
// the cap it becomes the one older file (path + ".1") and a new one starts.

// DefaultLogPath is in RAM (/var is tmpfs on OpenWrt), gone after a reboot.
const DefaultLogPath = "/var/log/urnetwork.log"

// logFile is an io.Writer for a log.Logger: each write is one line, written
// with its UTC time. Safe for concurrent use.
type logFile struct {
	path     string
	maxBytes int64
	now      func() time.Time

	stateLock sync.Mutex
	file      *os.File
	size      int64
}

// openLogFile appends to path, creating its directory.
func openLogFile(path string, maxBytes int64) (*logFile, error) {
	self := &logFile{path: path, maxBytes: maxBytes, now: time.Now}
	if err := self.openWithLock(); err != nil {
		return nil, err
	}
	return self, nil
}

func (self *logFile) openWithLock() error {
	if err := os.MkdirAll(filepath.Dir(self.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(self.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	self.file, self.size = f, fi.Size()
	return nil
}

func (self *logFile) Write(p []byte) (int, error) {
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	line := []byte(self.now().UTC().Format("2006-01-02 15:04:05Z "))
	line = append(line, p...)
	if 0 < self.size && self.maxBytes < self.size+int64(len(line)) {
		// the current file becomes the older one
		self.file.Close()
		self.file = nil
		if err := os.Rename(self.path, self.path+".1"); err != nil {
			return 0, err
		}
		if err := self.openWithLock(); err != nil {
			return 0, err
		}
	}
	if self.file == nil {
		return 0, os.ErrClosed
	}
	n, err := self.file.Write(line)
	self.size += int64(n)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (self *logFile) Close() error {
	self.stateLock.Lock()
	defer self.stateLock.Unlock()
	if self.file == nil {
		return nil
	}
	err := self.file.Close()
	self.file = nil
	return err
}

// printLog writes the older file and then the current one to out; false
// when there is neither.
func printLog(path string, out io.Writer) bool {
	found := false
	for _, p := range []string{path + ".1", path} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		found = true
		fmt.Fprint(out, string(b))
	}
	return found
}
