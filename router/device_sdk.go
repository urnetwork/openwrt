package router

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/urnetwork/connect/v2026"
	"github.com/urnetwork/sdk/v2026"
)

// The production Device: the sdk's DeviceLocal in the main network space,
// built as the linux daemon builds it (NetworkSpaceBootstrap.hpp,
// TunnelHost::NewDeviceLocked), with the router's own choices: no device RPC
// (there is no GUI), no extender (a router's TCP 443 is LuCI's, and its WAN
// takes no inbound connections), and a memory target sized for a router. The
// device runs as this router's client, which the network sign-in registers
// on the first start (client_sign_in.go).

// The main network space, as the linux and windows apps bootstrap it.
const (
	networkHostName = "bringyour.com"
	networkEnvName  = "main"
	linkHostName    = "ur.io"
)

type sdkDevice struct {
	manager    *sdk.NetworkSpaceManager
	space      *sdk.NetworkSpace
	device     *sdk.DeviceLocal
	ioLoop     *sdk.IoLoop
	tunnelDone chan struct{}
	doneOnce   sync.Once
}

// NewSdkDevice is the DeviceFactory the daemon runs with. ctx bounds the
// client registration. A failed start closes the network space it opened, so
// the daemon's retries do not each leave one running.
func NewSdkDevice(ctx context.Context, c *Config, jwt string, version string) (Device, error) {
	if err := ensureStateDir(c.StateDir); err != nil {
		return nil, err
	}
	manager := sdk.NewNetworkSpaceManager(filepath.Join(c.StateDir, "sdk"))
	started := false
	defer func() {
		if !started {
			manager.Close()
		}
	}()
	space := manager.UpdateNetworkSpaceValues(sdk.NewNetworkSpaceKey(networkHostName, networkEnvName), &sdk.NetworkSpaceValues{
		Bundled:                  true,
		NetExposeServerIps:       true,
		NetExposeServerHostNames: true,
		LinkHostName:             linkHostName,
		Wallet:                   "circle",
	})
	if space == nil {
		return nil, fmt.Errorf("no network space for %s", networkHostName)
	}
	local := space.GetAsyncLocalState().GetLocalState()
	clientJwt, err := signInClient(ctx, local, space.GetApi(), c.StateDir, jwt, routerClientRegistration(c, deviceDescription(), deviceSpec()))
	if err != nil {
		return nil, err
	}
	instanceId := local.GetInstanceId()
	if instanceId == nil {
		instanceId = sdk.NewId()
		if err := local.SetInstanceId(instanceId); err != nil {
			return nil, err
		}
	}
	settings := sdk.DefaultDeviceLocalSettings()
	settings.EnableRpc = false
	settings.ProvideExtenderEnabled = false
	settings.MemoryTargetByteCount = sdk.ByteCount(int64(c.MemoryMb) * 1024 * 1024)
	km, err := LoadKeyMaterial(c.StateDir)
	if err != nil {
		return nil, err
	}
	if km != nil {
		settings.KeyMaterial = sdk.NewDeviceLocalKeyMaterial(km.ClientKeySeed, km.ProvideTlsCertificatePem, km.ProvideTlsPrivateKeyPem)
	}
	device, err := sdk.NewDeviceLocal(space, clientJwt, deviceDescription(), deviceSpec(), version, instanceId, settings)
	if err != nil {
		return nil, err
	}
	if km == nil {
		if live := device.GetKeyMaterial(); live != nil && !live.IsEmpty() {
			saved := &KeyMaterial{ClientKeySeed: live.GetClientKeySeed(), ProvideTlsCertificatePem: live.GetProvideTlsCertificatePem(), ProvideTlsPrivateKeyPem: live.GetProvideTlsPrivateKeyPem()}
			if err := SaveKeyMaterial(c.StateDir, saved); err != nil {
				device.Close()
				return nil, err
			}
		}
	}
	started = true
	return &sdkDevice{manager: manager, space: space, device: device, tunnelDone: make(chan struct{})}, nil
}

func deviceDescription() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "openwrt"
}

func deviceSpec() string { return "openwrt " + runtime.GOARCH }

func (self *sdkDevice) SetProvideMode(mode string) {
	self.device.SetProvideControlMode(mode)
}

// Connect sets the best available exit, or the country's location from the
// platform's location list.
func (self *sdkDevice) Connect(ctx context.Context, location string) error {
	if location == "" {
		self.device.SetConnectLocation(&sdk.ConnectLocation{
			ConnectLocationId: &sdk.ConnectLocationId{BestAvailable: true},
			Name:              "Best available",
		})
		return nil
	}
	callback, results := connect.NewBlockingApiCallback[*sdk.FindLocationsResult](ctx)
	self.space.GetApi().GetProviderLocations(callback)
	var found *sdk.LocationResult
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r := <-results:
		if r.Error != nil {
			return r.Error
		}
		if r.Result == nil || r.Result.Locations == nil {
			return fmt.Errorf("the platform listed no locations")
		}
		for i := 0; i < r.Result.Locations.Len(); i++ {
			l := r.Result.Locations.Get(i)
			if l.LocationType == sdk.LocationTypeCountry && strings.EqualFold(l.CountryCode, location) {
				found = l
				break
			}
		}
	}
	if found == nil {
		return fmt.Errorf("no providers in %s right now", strings.ToUpper(location))
	}
	self.device.SetConnectLocation(&sdk.ConnectLocation{
		ConnectLocationId: &sdk.ConnectLocationId{LocationId: found.LocationId},
		Name:              found.Name,
		LocationType:      found.LocationType,
		Country:           found.Country,
		CountryCode:       found.CountryCode,
		CountryLocationId: found.LocationId,
		ProviderCount:     int32(found.ProviderCount),
	})
	return nil
}

// ioLoopDone closes the device's tunnelDone once.
type ioLoopDone struct{ device *sdkDevice }

func (self ioLoopDone) IoLoopDone() {
	self.device.doneOnce.Do(func() { close(self.device.tunnelDone) })
}

func (self *sdkDevice) StartTunnel(fd int) error {
	self.ioLoop = sdk.NewIoLoop(self.device, int32(fd), ioLoopDone{device: self})
	return nil
}

func (self *sdkDevice) TunnelDone() <-chan struct{} { return self.tunnelDone }

func (self *sdkDevice) Facts() TunnelFacts {
	facts := TunnelFacts{Address4: self.device.TunnelLocalAddress(), Address6: self.device.TunnelLocalAddressIpv6(),
		Prefix6: sdk.GetTunnelLocalPrefixLengthIpv6(), Dns4: sdk.GetDefaultTunnelDnsAddressIpv4(), Dns6: sdk.GetDefaultTunnelDnsAddressIpv6()}
	if l := self.device.TunnelDnsAddressesIpv4(); l != nil && l.Len() > 0 {
		facts.Dns4 = l.Get(0)
	}
	if l := self.device.TunnelDnsAddressesIpv6(); l != nil && l.Len() > 0 {
		facts.Dns6 = l.Get(0)
	}
	return facts
}

func (self *sdkDevice) ClientId() string {
	if id := self.device.GetClientId(); id != nil {
		return id.String()
	}
	return ""
}

func (self *sdkDevice) Close() {
	self.device.Close()
	self.manager.Close()
}
