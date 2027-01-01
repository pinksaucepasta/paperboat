package main

import (
	"context"
	"net"
	"slices"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/dnscap"
	"github.com/spf13/cobra"
)

const dnsProbeRounds = 2 // with resolv.conf's rotate the second lookup starts at the next server

// doctorNetworkProbes are this computer's DNS servers and its home relay.
func doctorNetworkProbes(command *cobra.Command, snapshot localapi.Snapshot) []doctorpkg.Probe {
	return []doctorpkg.Probe{
		{Code: "dns_servers", Run: func(ctx context.Context) doctorpkg.Check {
			host := doctorServerName(command)
			if name, _, err := net.SplitHostPort(host); err == nil {
				host = name
			}
			// Go's own resolver asks the DNS servers one by one, so a silent one is seen; the system's hides it
			// behind a slow lookup.
			resolver := dnscap.New()
			resolver.PreferGo = true
			return doctorDNSServersCheck(ctx, host, func(ctx context.Context) error {
				_, err := resolver.LookupNetIP(ctx, "ip", host)
				return err
			}, dnscap.SilentServers)
		}},
		{Code: "home_relay", Run: func(ctx context.Context) doctorpkg.Check {
			return doctorHomeRelayCheck(ctx, snapshot.HomeRelay, func(ctx context.Context) (localapi.RelayInventory, error) {
				paths, err := hostDependenciesOf(command.Context()).daemonPaths()
				if err != nil {
					return localapi.RelayInventory{}, err
				}
				local, err := localapi.NewClient(paths.SocketPath, 8*time.Second)
				if err != nil {
					return localapi.RelayInventory{}, err
				}
				return local.RelayInventory(ctx)
			})
		}},
	}
}

func doctorDNSServersCheck(ctx context.Context, host string, lookup func(context.Context) error, silent func() []string) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "dns_servers", Status: doctorpkg.StatusPass, Summary: "This computer's DNS servers answer."}
	if host == "" || net.ParseIP(host) != nil {
		check.Status, check.Summary = doctorpkg.StatusUnavailable, "DNS servers were not checked: the server is given by address."
		return check
	}
	var err error
	for round := 0; round < dnsProbeRounds && err == nil; round++ {
		err = lookup(ctx)
	}
	if dead := silent(); len(dead) > 0 {
		check.Status, check.Summary = doctorpkg.StatusWarning, silentDNSServers(dead)
		check.Recovery = "Remove it from this computer's network settings (on Linux /etc/resolv.conf or your network manager), or get it answering again. Until then name lookups here are slow or fail."
		return check
	}
	if err != nil {
		check.Status, check.Summary = doctorpkg.StatusWarning, "This computer cannot look up "+host+": "+err.Error()+"."
		check.Recovery = "Check this computer's network and DNS settings."
	}
	return check
}

func silentDNSServers(dead []string) string {
	if len(dead) == 1 {
		return "DNS server " + dead[0] + " does not answer."
	}
	return "DNS servers " + strings.Join(dead, ", ") + " do not answer."
}

// doctorHomeRelayCheck: with relays set up and no home relay, machines that need a relay cannot reach this computer.
func doctorHomeRelayCheck(ctx context.Context, home *localapi.HomeRelay, inventory func(context.Context) (localapi.RelayInventory, error)) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "home_relay", Status: doctorpkg.StatusPass, Summary: "This computer has a home relay."}
	if home != nil {
		return check
	}
	relays, err := inventory(ctx)
	if err != nil {
		check.Status, check.Summary = doctorpkg.StatusUnavailable, "The relays could not be listed."
		return check
	}
	listed, answered := false, false
	for _, candidate := range relays.Candidates {
		if slices.Contains(candidate.Roles, "relay") {
			listed, answered = true, answered || candidate.ProbedAt != 0
		}
	}
	switch {
	case !listed:
		check.Summary = "No relay is set up for this account."
		return check
	case !answered:
		check.Summary = "No relay answers from this computer."
	default:
		// Relays answer, so the service is choosing: the round that names the home relay runs just after it starts.
		check.Status, check.Summary = doctorpkg.StatusPending, "This computer is still choosing its home relay."
		return check
	}
	check.Status = doctorpkg.StatusWarning
	check.Recovery = "Machines that cannot reach this computer directly cannot connect to it. Check its network, firewall and DNS, then run `pb relay list`."
	return check
}
