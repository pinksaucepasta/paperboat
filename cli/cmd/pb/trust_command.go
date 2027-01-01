package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

// retryBrowserTrust asks paperboatd to re-run the machine guard's browser HTTPS trust step (administrator op: it
// changes the computer's certificate trust); tests replace it.
var retryBrowserTrust = func(ctx context.Context) error {
	_, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpTrust})
	return err
}

// installBrowserStores puts the local certificate into the user's browser stores; tests replace it.
var installBrowserStores = machineguard.InstallUserTrust

// unopenedBrowsers is replaced in tests.
var unopenedBrowsers = machineguard.UnopenedBrowsers

func trustCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "trust",
		Short: "Set up browser HTTPS for local services (shows the certificate prompt again)",
		Long: "Set up browser HTTPS for *.<local access domain> URLs. Runs only the certificate trust step that install runs:\n" +
			"on a Mac it shows the certificate dialog again (approve it with your admin password at the Mac's screen).\n" +
			"Nothing else is changed; when browser HTTPS is already set up it says so and does nothing.",
		Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			status, err := installedGuardStatus(command.Context())
			if err != nil || !status.Ready {
				return errors.New("Paperboat's local service is not running; run `pb doctor` to see why")
			}
			// The service sets up the system's list; browsers on Linux keep their own, in this user's home.
			if len(status.RootCA) > 0 {
				if err := installBrowserStores(command.Context(), status.RootCA); err != nil {
					return refusalError("This computer's browsers don't trust Paperboat's certificate yet: " + err.Error())
				}
				for _, browser := range unopenedBrowsers() {
					fmt.Fprintf(command.ErrOrStderr(), "%s does not trust Paperboat's certificate yet, because it was never opened. Open it once, then run `pb trust` again.\n", browser)
				}
			}
			if status.TrustReady {
				_, err = fmt.Fprintln(command.OutOrStdout(), "Browser HTTPS is already set up.")
				return err
			}
			if status.CABundle != "" { // without root there is nothing to retry
				_, err = fmt.Fprintln(command.OutOrStdout(), trustPendingMessage(status, ""))
				return err
			}
			why := trustNotTrusted
			if trustPromptsAtScreen {
				if blocked := macPromptBlocked(command.Context()); blocked != "" {
					_, err = fmt.Fprintln(command.ErrOrStderr(), browserTrustPendingMessage(runtime.GOOS, status.BrowserDomain, blocked))
					return err
				}
				// The prompt comes from the service, whose output goes to its log: say here where to look. Not yet without
				// root: adminDo re-runs this command with sudo, and that run says it.
				if os.Geteuid() == 0 {
					fmt.Fprintln(command.ErrOrStderr(), "Approve the Paperboat certificate prompt on this Mac's screen with an administrator's password.")
				}
				why = trustNotApproved
			}
			err = retryBrowserTrust(command.Context())
			var apiErr *adminapi.Error
			if errors.As(err, &apiErr) && apiErr.Code == adminapi.CodeTrustPending {
				_, err = fmt.Fprintln(command.ErrOrStderr(), browserTrustPendingMessage(runtime.GOOS, status.BrowserDomain, why))
				return err
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(command.OutOrStdout(), "Browser HTTPS is set up.")
			return err
		},
		SilenceUsage: true, SilenceErrors: true,
	}
}
