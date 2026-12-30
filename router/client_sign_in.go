package router

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/urnetwork/sdk/v2026"
)

// The router's client. `urnetwork login` keeps the network sign-in the auth
// code gives (by_jwt): it names the account but no client, and the sdk's
// device runs only as a client (sdk.NewDeviceLocal refuses a sign-in without
// a client_id claim). So a device start first makes this router one of the
// account's clients, as the apps do after their sign-in: the network sign-in
// registers a client (network/auth-client, with the router's name and spec,
// which makes the account's device list entry), and the client's sign-in is
// kept in the network space's local state, where the sdk renews it.
//
// A router that only provides, publicly (provide_mode always, no LAN VPN),
// registers as a provider install (AuthNetworkClientArgs.ProvideIntent), as
// a headless provider does: the account's client limits do not hold it back,
// and it is not one of the account's peers. Any other router registers as a
// device of the account, under its limits.
//
// The sdk's local state holds the sign-ins from then on: the sdk renews the
// network sign-in there too, so the jwt file login wrote stops matching it.
// A marker (jwtImportedFile: the sha256 of the jwt file the local state took,
// and the client's role) tells a new login, which starts a new client, from a
// restart, which keeps the client and the renewed sign-ins. A change of role
// (the router starts or stops routing the LAN) registers a new client too.
// Logout removes the local state and the marker with the rest of the
// identity.

// The roles of a router's client, as the marker records them.
const (
	clientRoleDevice   = "device"
	clientRoleProvider = "provider"
)

// clientSignInStore keeps the network and client sign-ins: the sdk's
// *LocalState of the network space.
type clientSignInStore interface {
	GetByJwt() string
	SetByJwt(byJwt string) error
	GetByClientJwt() string
	SetByClientJwt(byClientJwt string) error
}

// clientRegistrar registers a client under the network sign-in: the sdk's
// *Api of the network space.
type clientRegistrar interface {
	SetByJwt(byJwt string)
	AuthNetworkClientSyncWithContext(ctx context.Context, args *sdk.AuthNetworkClientArgs) (*sdk.AuthNetworkClientResult, error)
}

// clientRefusedError is the platform's answer that it will not register this
// router now, for example the account's client limit. It can change (a slot
// frees up), so the daemon tries again later like any other failure.
type clientRefusedError struct {
	message string
}

func (self *clientRefusedError) Error() string {
	return "the account did not add this router: " + self.message
}

// clientRegistration is what a router registers as.
type clientRegistration struct {
	description   string
	spec          string
	provideIntent bool
}

// routerClientRegistration is this router's registration for its
// configuration.
func routerClientRegistration(c *Config, description string, spec string) clientRegistration {
	return clientRegistration{description: description, spec: spec, provideIntent: c.ProvideMode == ProvideAlways && !c.Vpn}
}

func (self clientRegistration) role() string {
	if self.provideIntent {
		return clientRoleProvider
	}
	return clientRoleDevice
}

// signInClient returns the client sign-in the device runs with for the saved
// sign-in (the jwt file in stateDir), registering this router as a client
// first when it has none for this sign-in and role. A sign-in that already
// names a client (one written by hand) is used as it is. The new client's
// sign-in is kept before it is returned, so a device start that fails
// afterwards reuses it instead of registering another client.
func signInClient(ctx context.Context, store clientSignInStore, registrar clientRegistrar, stateDir string, byJwt string, registration clientRegistration) (string, error) {
	if jwtHasClaim(byJwt, "client_id") {
		return byJwt, nil
	}
	if !jwtHasClaim(byJwt, "network_id") {
		return "", errors.New("the saved sign-in is not a URnetwork sign-in: urnetwork login <auth code>")
	}
	importedDigest, importedRole, err := readJwtImported(stateDir)
	if err != nil {
		return "", err
	}
	switch {
	case importedDigest != jwtDigest(byJwt) || store.GetByJwt() == "":
		// a new sign-in: the sdk forgets the previous sign-in's client
		if err := store.SetByJwt(byJwt); err != nil {
			return "", fmt.Errorf("keep the sign-in: %w", err)
		}
	case importedRole != registration.role() && store.GetByClientJwt() != "":
		// the router's role changed: its client was registered for the other
		if err := store.SetByClientJwt(""); err != nil {
			return "", fmt.Errorf("forget the client: %w", err)
		}
	}
	if clientJwt := store.GetByClientJwt(); clientJwt != "" {
		return clientJwt, nil
	}
	registrar.SetByJwt(store.GetByJwt())
	result, err := registrar.AuthNetworkClientSyncWithContext(ctx, &sdk.AuthNetworkClientArgs{
		DeviceDescription: registration.description,
		DeviceSpec:        registration.spec,
		ProvideIntent:     registration.provideIntent,
	})
	if err != nil {
		return "", fmt.Errorf("register this router: %w", err)
	}
	if result == nil {
		return "", errors.New("register this router: no answer")
	}
	if result.Error != nil {
		message := result.Error.Message
		if message == "" && result.Error.ClientLimitExceeded {
			message = "the account is at its limit of clients"
		}
		if message == "" {
			message = "refused"
		}
		return "", &clientRefusedError{message: message}
	}
	if !jwtHasClaim(result.ByClientJwt, "client_id") {
		return "", errors.New("register this router: the platform returned no client sign-in")
	}
	if err := store.SetByClientJwt(result.ByClientJwt); err != nil {
		return "", fmt.Errorf("keep this router's client: %w", err)
	}
	if err := writeJwtImported(stateDir, byJwt, registration.role()); err != nil {
		return "", err
	}
	return result.ByClientJwt, nil
}

// jwtHasClaim reports whether the token's payload holds a non-empty string
// claim. The signature is not checked: the server is the authority, and this
// only tells a network sign-in from a client sign-in.
func jwtHasClaim(jwt string, claim string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return false
	}
	claims := map[string]any{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return false
	}
	value, ok := claims[claim].(string)
	return ok && value != ""
}

// readJwtImported returns the marker's digest and role, empty when there is
// no marker.
func readJwtImported(stateDir string) (digest string, role string, returnErr error) {
	b, err := os.ReadFile(filepath.Join(stateDir, jwtImportedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(string(b))
	if 0 < len(fields) {
		digest = fields[0]
	}
	if 1 < len(fields) {
		role = fields[1]
	}
	return digest, role, nil
}

func writeJwtImported(stateDir string, byJwt string, role string) error {
	return writePrivate(filepath.Join(stateDir, jwtImportedFile), []byte(jwtDigest(byJwt)+" "+role+"\n"))
}

func jwtDigest(byJwt string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(byJwt)))
	return hex.EncodeToString(sum[:])
}
