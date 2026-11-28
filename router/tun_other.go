//go:build !linux

package router

import "fmt"

// OpenTun is Linux only; the daemon runs on OpenWrt.
func OpenTun(name string) (int, error) {
	return -1, fmt.Errorf("a tun device needs Linux")
}
