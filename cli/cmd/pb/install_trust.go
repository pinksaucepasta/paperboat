package main

import (
	"context"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// Read the installed guard's authenticated status after installation or pairing,
// including when a ready guard was reused. Browser trust is separate from service
// readiness and must not turn a committed installation into a failed command.
func installedTrustWarnings(ctx context.Context) []string {
	status, err := installedGuardStatus(ctx)
	if err != nil || !status.Ready || status.TrustReady {
		return nil
	}
	return []string{browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain)}
}

// installedGuardStatus asks the installed machine guard for its status (2 s bound).
var installedGuardStatus = func(ctx context.Context) (machineguard.RuntimeStatus, error) {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, err := machineguard.Connect(probe, machineguard.DefaultSocket())
	if err != nil {
		return machineguard.RuntimeStatus{}, err
	}
	defer client.Close()
	return client.Status(probe)
}

// browserTrustPendingMessage is what install, pairing, `pb status` and `pb doctor` say while the local certificate
// is not trusted: the dialog was cancelled, denied or left for its 2 minutes, or nobody was at the Mac's screen to be
// asked. It never claims a refusal: install still completes.
func browserTrustPendingMessage(goos, domain string) string {
	where := "Browser HTTPS"
	if domain != "" {
		where += " for *." + domain
	}
	retry := "run `pb trust`"
	if goos == "darwin" {
		retry = "run `pb trust` while at this Mac and approve the prompt"
	}
	return where + " isn't set up: its certificate isn't trusted on this computer yet. Everything else works. To enable it, " + retry + "."
}
