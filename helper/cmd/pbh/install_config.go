package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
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
func existingInstallConfig(dir string, fs *flag.FlagSet) (selfhost.Config, bool, error) {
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
	fs.Visit(func(f *flag.Flag) {
		if err != nil {
			return
		}
		if s, ok := staged[f.Name]; ok {
			err = matchStoredTrustFile(dir, s.file, f.Name, f.Value.String(), s.stored)
			return
		}
		if value, ok := expected[f.Name]; ok && value != f.Value.String() {
			err = commandError(fmt.Sprintf("existing --%s differs; omit that flag to preserve installation settings", f.Name))
		}
	})
	return c, true, err
}

// freshInstallConfig is the node that the install line's server wants: both roles, in its region, under its name. What of them runs is
// chosen in the console or the admin panel.
func freshInstallConfig(ctx context.Context, fs *flag.FlagSet, target containers.JoinTarget) (selfhost.Config, error) {
	named := target.Node != nil && target.Node.EndpointHost != ""
	host := fs.Lookup("endpoint-host").Value.String()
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
		return selfhost.Config{}, commandError("--endpoint-host must be this machine's public IPv4 address: the install line gives the node its name")
	}
	c := selfhost.Config{Name: target.Name, EndpointHost: host, Listen: fs.Lookup("claim-listen").Value.String(), BrowserAccess: true}
	if target.Node != nil {
		c.PreviewDomain, c.TunnelDomain, c.RuntimeDomain = target.Node.PreviewDomain, target.Node.TunnelDomain, target.Node.RuntimeDomain
	}
	if named {
		c.EndpointHost = target.Node.EndpointHost
	}
	if err := edgeports.CheckRouteDomains(c.PreviewDomain, c.TunnelDomain, c.RuntimeDomain); err != nil {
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
		c.PreviewDomain == target.Node.PreviewDomain && c.TunnelDomain == target.Node.TunnelDomain && c.RuntimeDomain == target.Node.RuntimeDomain
}
