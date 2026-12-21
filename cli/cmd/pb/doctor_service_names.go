package main

import (
	"context"
	"slices"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

func probeDoctorServiceNames(ctx context.Context) doctorpkg.Check {
	status, err := installDependenciesOf(ctx).guardStatus(ctx)
	if err != nil {
		status = machineguard.RuntimeStatus{}
	}
	return doctorServiceNamesCheck(ctx, status, lookupLocalName)
}

// doctorServiceNamesCheck: a published LAN service's name (<service>.<machine>.<domain>) resolves to its local
// 127.100.128.x only through the machine guard's DNS server, which the OS asks for the local access domain. The check
// resolves the probe name only that server answers; without it service names reach the public wildcard (the browser
// gateway) and only the service's address works.
func doctorServiceNamesCheck(ctx context.Context, status machineguard.RuntimeStatus, lookup func(context.Context, string) ([]string, error)) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "service_names"}
	if status.BrowserDomain == "" {
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "Published service names are not set up on this computer."
		return check
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addresses, err := lookup(ctx, localdns.ProbeLabel+"."+status.BrowserDomain)
	if err == nil && slices.Contains(addresses, machineloopback.LocalDNS.Addr().String()) {
		check.Status = doctorpkg.StatusPass
		check.Summary = "Published service names resolve on this computer."
		return check
	}
	check.Status = doctorpkg.StatusWarning
	check.Summary = "Published service names under " + status.BrowserDomain + " do not resolve on this computer"
	if status.LocalDNS != "" {
		check.Summary += " (" + status.LocalDNS + ")"
	}
	check.Summary += "."
	check.Recovery = "Use the service's address from `pb service ls` (127.100.128.x); it works in every app. On Linux, service names need systemd-resolved."
	check.Fix = "pb service ls"
	return check
}
