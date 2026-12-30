package router

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/urnetwork/sdk/v2026"
)

// Synthetic sign-ins: the claims the platform's tokens carry, made up ids, and
// a signature nothing checks (the server is the authority; the router and the
// sdk only read the claims).
const (
	testNetworkId = "00000000-0000-4000-8000-00000000a001"
	testUserId    = "00000000-0000-4000-8000-00000000a002"
	testClientId  = "00000000-0000-4000-8000-00000000c001"
	testDeviceId  = "00000000-0000-4000-8000-00000000d001"
)

// a router that routes its LAN: a device of the account
var testRegistration = clientRegistration{description: "router-test", spec: "openwrt arm64"}

func testJwt(claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".c2lnbmF0dXJl"
}

// The network sign-in an auth code gives: an account, no client.
func testNetworkJwt(iat int64) string {
	return testJwt(map[string]any{"network_id": testNetworkId, "user_id": testUserId, "network_name": "test-network",
		"create_time": "2026-12-01T00:00:00Z", "iat": iat, "exp": iat + 30*24*3600})
}

func testClientJwt(clientId string) string {
	return testJwt(map[string]any{"network_id": testNetworkId, "user_id": testUserId, "client_id": clientId,
		"device_id": testDeviceId, "iat": 1797000000, "exp": 1797000000 + 30*24*3600})
}

// fakeRegistrar is the platform's network/auth-client.
type fakeRegistrar struct {
	mu      sync.Mutex
	byJwt   string
	calls   []sdk.AuthNetworkClientArgs
	callJwt []string
	result  *sdk.AuthNetworkClientResult
	err     error
}

func (self *fakeRegistrar) SetByJwt(byJwt string) {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.byJwt = byJwt
}

func (self *fakeRegistrar) AuthNetworkClientSyncWithContext(ctx context.Context, args *sdk.AuthNetworkClientArgs) (*sdk.AuthNetworkClientResult, error) {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.calls = append(self.calls, *args)
	self.callJwt = append(self.callJwt, self.byJwt)
	if self.err != nil {
		return nil, self.err
	}
	if self.result != nil {
		return self.result, nil
	}
	clientId := testClientId[:len(testClientId)-1] + string(rune('0'+len(self.calls)))
	return &sdk.AuthNetworkClientResult{ByClientJwt: testClientJwt(clientId)}, nil
}

// The sdk's own local state of a network space, in a test directory.
func testLocalState(t *testing.T) *sdk.LocalState {
	t.Helper()
	async := sdk.NewAsyncLocalState(t.TempDir())
	t.Cleanup(async.Close)
	return async.GetLocalState()
}

// The root cause of a router that says "Signed in" and never shows up on the
// account: the auth code's sign-in names the account and no client, and it
// went to the sdk's device as it was, which refuses a sign-in without a
// client (TestSdkDeviceRefusesANetworkSignIn), before any request reached the
// platform: no client and no device were ever made. A start now registers
// this router as one of the account's clients, with its name and spec, and
// the device runs with that client's sign-in.
func TestNetworkSignInRegistersThisRouterAsAClient(t *testing.T) {
	state := t.TempDir()
	networkJwt := testNetworkJwt(1797000000)
	if err := SaveJwt(state, networkJwt); err != nil {
		t.Fatal(err)
	}
	saved, _ := LoadJwt(state)
	if jwtHasClaim(saved, "client_id") {
		t.Fatal("the fixture's sign-in must be a network sign-in, as login saves it")
	}
	store := testLocalState(t)
	registrar := &fakeRegistrar{}
	clientJwt, err := signInClient(context.Background(), store, registrar, state, saved, testRegistration)
	if err != nil {
		t.Fatal(err)
	}
	if len(registrar.calls) != 1 || registrar.callJwt[0] != networkJwt {
		t.Fatalf("registrations %d, with the network sign-in: %v", len(registrar.calls), registrar.callJwt)
	}
	if args := registrar.calls[0]; args.DeviceDescription != "router-test" || args.DeviceSpec != "openwrt arm64" || args.ClientId != nil || args.SourceClientId != nil || args.ProvideIntent {
		t.Fatalf("registration %+v", args)
	}
	if !jwtHasClaim(clientJwt, "client_id") || clientJwt == networkJwt {
		t.Fatalf("the device would run with %q, not a client sign-in", clientJwt)
	}
	if store.GetByClientJwt() != clientJwt || store.GetByJwt() != networkJwt || store.GetInstanceId() == nil {
		t.Fatal("the client sign-in was not kept in the sdk's local state")
	}
}

// A restart keeps the client: the same sign-in registers nothing more, so a
// router that restarts (or retries a failed start) does not fill the account
// with clients.
func TestRestartKeepsThisRoutersClient(t *testing.T) {
	state := t.TempDir()
	networkJwt := testNetworkJwt(1797000000)
	SaveJwt(state, networkJwt)
	store := testLocalState(t)
	registrar := &fakeRegistrar{}
	first, err := signInClient(context.Background(), store, registrar, state, networkJwt, testRegistration)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		again, err := signInClient(context.Background(), store, registrar, state, networkJwt, testRegistration)
		if err != nil || again != first {
			t.Fatalf("restart %d: %v, same client %v", i, err, again == first)
		}
	}
	if len(registrar.calls) != 1 {
		t.Fatalf("%d registrations for one sign-in", len(registrar.calls))
	}
}

// renewingStore is the sdk's local state after the sdk renewed the network
// sign-in: it holds a newer token than the jwt file login wrote.
type renewingStore struct {
	byJwt       string
	byClientJwt string
	setByJwt    int
}

func (self *renewingStore) GetByJwt() string { return self.byJwt }
func (self *renewingStore) SetByJwt(byJwt string) error {
	self.setByJwt++
	if byJwt != self.byJwt {
		self.byClientJwt = ""
	}
	self.byJwt = byJwt
	return nil
}
func (self *renewingStore) GetByClientJwt() string { return self.byClientJwt }
func (self *renewingStore) SetByClientJwt(byClientJwt string) error {
	self.byClientJwt = byClientJwt
	return nil
}

// The sdk renews the network sign-in in its local state, so the jwt file no
// longer matches it. A restart after a renewal keeps the renewed sign-in and
// the client; only a new login (a new jwt file) starts a new client.
func TestRenewedSignInKeepsTheClientUntilANewLogin(t *testing.T) {
	state := t.TempDir()
	loginJwt := testNetworkJwt(1797000000)
	SaveJwt(state, loginJwt)
	store := &renewingStore{}
	registrar := &fakeRegistrar{}
	first, err := signInClient(context.Background(), store, registrar, state, loginJwt, testRegistration)
	if err != nil {
		t.Fatal(err)
	}
	// the sdk's renewal, as replaceNetworkByJwt does it: the client stays
	renewed := testNetworkJwt(1797500000)
	store.byJwt = renewed
	again, err := signInClient(context.Background(), store, registrar, state, loginJwt, testRegistration)
	if err != nil || again != first || store.byJwt != renewed || len(registrar.calls) != 1 {
		t.Fatalf("after a renewal: %v, same client %v, renewed kept %v, registrations %d", err, again == first, store.byJwt == renewed, len(registrar.calls))
	}
	// a new login
	newLogin := testNetworkJwt(1797900000)
	SaveJwt(state, newLogin)
	second, err := signInClient(context.Background(), store, registrar, state, newLogin, testRegistration)
	if err != nil || second == first || len(registrar.calls) != 2 || registrar.callJwt[1] != newLogin {
		t.Fatalf("a new login: %v, new client %v, registrations %d", err, second != first, len(registrar.calls))
	}
}

// The platform's refusal (the account's client limit, for one) is the start's
// error, word for word, and keeps nothing, so the next try asks again.
func TestRegistrationRefusalIsTheStartError(t *testing.T) {
	state := t.TempDir()
	networkJwt := testNetworkJwt(1797000000)
	SaveJwt(state, networkJwt)
	store := testLocalState(t)
	registrar := &fakeRegistrar{result: &sdk.AuthNetworkClientResult{Error: &sdk.AuthNetworkClientError{ClientLimitExceeded: true, Message: "Too many clients."}}}
	_, err := signInClient(context.Background(), store, registrar, state, networkJwt, testRegistration)
	var refused *clientRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Too many clients.") {
		t.Fatalf("refusal: %v", err)
	}
	if store.GetByClientJwt() != "" {
		t.Fatal("a refused registration kept a client")
	}
	// a transport failure, such as no DNS yet after a boot
	registrar.result, registrar.err = nil, errors.New("lookup api.example: no such host")
	if _, err := signInClient(context.Background(), store, registrar, state, networkJwt, testRegistration); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Fatalf("transport failure: %v", err)
	}
}

// A router that only provides publicly registers as a provider install, so
// the account's client limits (a free account's connected clients) do not
// hold it back; a router that routes its LAN, or provides only to the
// account's own devices, is a device of the account. Changing between the two
// registers a new client for the new role.
func TestProviderOnlyRouterRegistersAsAProviderInstall(t *testing.T) {
	description, spec := "router-test", "openwrt arm64"
	for _, c := range []struct {
		config  Config
		provide bool
	}{
		{Config{ProvideMode: ProvideAlways}, true},
		{Config{ProvideMode: ProvideAlways, Vpn: true}, false},
		{Config{ProvideMode: ProvideNetwork}, false},
		{Config{ProvideMode: ProvideNever, Vpn: true}, false},
	} {
		if r := routerClientRegistration(&c.config, description, spec); r.provideIntent != c.provide || r.description != description || r.spec != spec {
			t.Errorf("%+v: %+v", c.config, r)
		}
	}
	state := t.TempDir()
	networkJwt := testNetworkJwt(1797000000)
	SaveJwt(state, networkJwt)
	store := testLocalState(t)
	registrar := &fakeRegistrar{}
	provider := routerClientRegistration(&Config{ProvideMode: ProvideAlways}, description, spec)
	first, err := signInClient(context.Background(), store, registrar, state, networkJwt, provider)
	if err != nil || len(registrar.calls) != 1 || !registrar.calls[0].ProvideIntent {
		t.Fatalf("provider: %v %+v", err, registrar.calls)
	}
	if again, err := signInClient(context.Background(), store, registrar, state, networkJwt, provider); err != nil || again != first || len(registrar.calls) != 1 {
		t.Fatalf("provider restart: %v, same %v, registrations %d", err, again == first, len(registrar.calls))
	}
	// the LAN VPN turned on: a device of the account now
	device := routerClientRegistration(&Config{ProvideMode: ProvideAlways, Vpn: true}, description, spec)
	second, err := signInClient(context.Background(), store, registrar, state, networkJwt, device)
	if err != nil || second == first || len(registrar.calls) != 2 || registrar.calls[1].ProvideIntent || registrar.callJwt[1] != networkJwt {
		t.Fatalf("role change: %v, new %v, %+v", err, second != first, registrar.calls)
	}
	if again, err := signInClient(context.Background(), store, registrar, state, networkJwt, device); err != nil || again != second || len(registrar.calls) != 2 {
		t.Fatalf("device restart: %v, same %v, registrations %d", err, again == second, len(registrar.calls))
	}
}

// A client sign-in written into the jwt file by hand is used as it is.
func TestClientSignInIsUsedAsIs(t *testing.T) {
	state := t.TempDir()
	clientJwt := testClientJwt(testClientId)
	store := testLocalState(t)
	registrar := &fakeRegistrar{}
	got, err := signInClient(context.Background(), store, registrar, state, clientJwt, testRegistration)
	if err != nil || got != clientJwt || len(registrar.calls) != 0 {
		t.Fatalf("%v, same %v, registrations %d", err, got == clientJwt, len(registrar.calls))
	}
	if _, err := signInClient(context.Background(), store, registrar, state, "e2e-jwt", testRegistration); err == nil {
		t.Fatal("a sign-in that is not a token was accepted")
	}
}

// The sdk's contract the fix rests on: its device refuses a sign-in without a
// client_id claim, the sign-in an auth code gives, and does so first, before it
// touches the network space or the platform. This is the error the routers
// got, in their daemon's one log line.
func TestSdkDeviceRefusesANetworkSignIn(t *testing.T) {
	_, err := sdk.NewDeviceLocal(nil, testNetworkJwt(1797000000), "router-test", "openwrt arm64", "test", sdk.NewId(), sdk.DefaultDeviceLocalSettings())
	if err == nil || !strings.Contains(err.Error(), "client_id") {
		t.Fatalf("the sdk took a network sign-in: %v", err)
	}
}
