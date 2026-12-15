package router

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The state directory (Config.StateDir, mode 0700) keeps:
//
//	jwt             the network sign-in (by_jwt), 0600, written by `urnetwork login`
//	jwt.imported    the sha256 of the jwt the sdk's local state took, and the
//	                role of the client it registered (client_sign_in.go)
//	key/            the device identity: client key seed and provider TLS, 0600
//	sdk/            the sdk's own network space storage, with this router's
//	                client sign-in and the renewed network sign-in
//
// It lives on the overlay so the router keeps its identity across reboots;
// logs and the control socket stay in RAM (/var).

const (
	jwtFile         = "jwt"
	jwtImportedFile = "jwt.imported"
	keyDir          = "key"
	clientSeed      = "client_key_seed"
	provideCrt      = "provide_tls.crt"
	provideKey      = "provide_tls.key"
)

// KeyMaterial is the device identity the sdk uses.
type KeyMaterial struct {
	ClientKeySeed            []byte
	ProvideTlsCertificatePem []byte
	ProvideTlsPrivateKeyPem  []byte
}

func ensureStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// writePrivate writes a file 0600 through a temporary file and a rename.
func writePrivate(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadJwt returns the saved sign-in, "" when signed out.
func LoadJwt(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, jwtFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// SaveJwt keeps a sign-in.
func SaveJwt(dir, jwt string) error {
	if strings.TrimSpace(jwt) == "" {
		return fmt.Errorf("empty sign-in")
	}
	if err := ensureStateDir(dir); err != nil {
		return err
	}
	return writePrivate(filepath.Join(dir, jwtFile), []byte(strings.TrimSpace(jwt)+"\n"))
}

// Logout removes the sign-in, the identity and the sdk's storage, as the
// linux daemon's logout deletes the device identity it keeps.
func Logout(dir string) error {
	for _, name := range []string{jwtFile, jwtImportedFile, keyDir, "sdk"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// LoadKeyMaterial returns the saved identity, nil when there is none.
func LoadKeyMaterial(dir string) (*KeyMaterial, error) {
	read := func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, keyDir, name))
	}
	seed, err := read(clientSeed)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	crt, err := read(provideCrt)
	if err != nil {
		return nil, err
	}
	key, err := read(provideKey)
	if err != nil {
		return nil, err
	}
	return &KeyMaterial{ClientKeySeed: seed, ProvideTlsCertificatePem: crt, ProvideTlsPrivateKeyPem: key}, nil
}

// SaveKeyMaterial keeps an identity the first time; an existing one is never
// replaced.
func SaveKeyMaterial(dir string, km *KeyMaterial) error {
	if km == nil || len(km.ClientKeySeed) == 0 {
		return nil
	}
	if existing, err := LoadKeyMaterial(dir); err != nil || existing != nil {
		return err
	}
	d := filepath.Join(dir, keyDir)
	if err := ensureStateDir(d); err != nil {
		return err
	}
	// the seed last: a partial write leaves no seed, which reads as no identity
	for _, f := range []struct {
		name string
		data []byte
	}{{provideCrt, km.ProvideTlsCertificatePem}, {provideKey, km.ProvideTlsPrivateKeyPem}, {clientSeed, km.ClientKeySeed}} {
		if err := writePrivate(filepath.Join(d, f.name), f.data); err != nil {
			return err
		}
	}
	return nil
}
