//go:build linux

package router

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// OpenTun creates (or attaches to) the tun device name with no packet
// information header, as the sdk's IoLoop reads and writes raw IP packets.
// The fd is non-blocking and close-on-exec; the IoLoop takes it.
func OpenTun(name string) (int, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return -1, fmt.Errorf("open /dev/net/tun: %w (is kmod-tun installed?)", err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("TUNSETIFF %s: %w", name, err)
	}
	return fd, nil
}

func closeFd(fd int) error { return unix.Close(fd) }
