//go:build openwrt_e2e

package router

import (
	"context"
	"errors"
)

// buildLogin, in the build tests/openwrt-installer.sh installs in OpenWrt
// containers (go build -tags openwrt_e2e), signs in without the platform:
// the auth code e2e-good-code gives the sign-in e2e-jwt, and any other code
// is refused. Release builds never carry this file.
var buildLogin = func(ctx context.Context, authCode string) (string, error) {
	if authCode != "e2e-good-code" {
		return "", errors.New("invalid auth code")
	}
	return "e2e-jwt", nil
}
