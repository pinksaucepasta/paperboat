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
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, err := machineguard.Connect(probe, machineguard.DefaultSocket)
	if err != nil {
		return nil
	}
	defer client.Close()
	status, err := client.Status(probe)
	if err != nil || !status.Ready || status.TrustReady {
		return nil
	}
	return []string{browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain)}
}

// browserTrustPendingMessage is what install, pairing, `pb status` and `pb doctor` say while the local certificate
// was not approved (dialog cancelled, denied or left for its 2 minutes): install still completes.
func browserTrustPendingMessage(goos, domain string) string {
	where := "Browser HTTPS"
	if domain != "" {
		where += " for *." + domain
	}
	retry := "run `pb install` again and approve the certificate prompt"
	switch goos {
	case "darwin":
		retry = "run `pb install` again while at this Mac and approve the prompt"
	case "windows":
		retry = "run `pb install` again and approve the Windows certificate prompt"
	}
	return where + " isn't set up: the certificate wasn't approved. Everything else works. To enable it, " + retry + "."
}
