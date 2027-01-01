package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// installationMode is what this node was installed with. The stored capability for an edge is "tunnel".
func installationMode(c selfhost.Config) string {
	if len(c.Components) == 2 {
		return "both"
	}
	return c.Components[0].Capability
}

// Upgrades retain the installation owner's settings. Explicit conflicting
// settings are refused before images or protected state can be changed.
func existingInstallConfig(dir string, src flagSource) (selfhost.Config, bool, error) {
	c, err := selfhost.ReadConfig(dir)
	if errors.Is(err, os.ErrNotExist) {
		return selfhost.Config{}, false, nil
	}
	if err != nil {
		return c, false, err
	}
	expected := map[string]string{"endpoint-host": selfhost.ClaimHost(c), "claim-listen": c.Listen}
	staged := map[string]struct {
		file   trustFile
		stored string
	}{"control-ca": {controlCAFile, c.ControlCA}}
	src.visitChanged(func(name, value string) {
		if err != nil {
			return
		}
		if s, ok := staged[name]; ok {
			err = matchStoredTrustFile(dir, s.file, name, value, s.stored)
			return
		}
		if want, ok := expected[name]; ok && want != value {
			err = commandError(fmt.Sprintf("existing --%s differs; omit that flag to preserve installation settings", name))
		}
	})
	return c, true, err
}

// freshInstallConfig is the node that the install line's server wants: both roles, in its region, under its name. What of them runs is
// chosen in the console or the admin panel.
func freshInstallConfig(ctx context.Context, src flagSource, target containers.JoinTarget) (selfhost.Config, error) {
	named := target.Node != nil && target.Node.EndpointHost != ""
	host := src.flagValue("endpoint-host")
	if host == "" {
		network := "tcp"
		if named {
			network = "tcp4" // its DNS name gets an IPv4 address first
		}
		var err error
		if host, err = publicAddress(ctx, network); err != nil {
			return selfhost.Config{}, err
		}
	}
	if ip, err := netip.ParseAddr(host); named && (err != nil || !ip.Is4()) {
		return selfhost.Config{}, commandError("--endpoint-host must be this machine's public IPv4 address: the install command gives the node its name")
	}
	c := selfhost.Config{Name: target.Name, EndpointHost: host, Listen: src.flagValue("claim-listen"), BrowserAccess: true}
	if target.Node != nil {
		c.TunnelDomain, c.RuntimeDomain = target.Node.TunnelDomain, target.Node.RuntimeDomain
	}
	if named {
		c.EndpointHost = target.Node.EndpointHost
	}
	if err := edgeports.CheckRouteDomains(c.TunnelDomain, c.RuntimeDomain); err != nil {
		return c, err
	}
	for _, v := range edgeports.NodeComponents("both") {
		c.Components = append(c.Components, selfhost.Component{Capability: v.Capability, TCPPort: v.TCP, QUICPort: v.QUIC, Region: target.Region, FailureDomain: host})
	}
	return c, nil
}

// installedFor reports whether an earlier try with the same install line made c.
func installedFor(c selfhost.Config, target containers.JoinTarget) bool {
	same := len(c.Components) == 2 && c.Name == target.Name
	for _, component := range c.Components {
		same = same && component.Region == target.Region
	}
	if target.Node == nil {
		return same
	}
	return same && (target.Node.EndpointHost == "" || c.EndpointHost == target.Node.EndpointHost) &&
		c.TunnelDomain == target.Node.TunnelDomain && c.RuntimeDomain == target.Node.RuntimeDomain
}
