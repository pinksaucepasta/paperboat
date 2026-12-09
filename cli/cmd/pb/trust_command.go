package main

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

// retryBrowserTrust asks paperboatd to re-run the machine guard's browser HTTPS trust step (administrator op: it
// changes the computer's certificate trust); tests replace it.
var retryBrowserTrust = func(ctx context.Context) error {
	_, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpTrust})
	return err
}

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
			if status.TrustReady {
				_, err = fmt.Fprintln(command.OutOrStdout(), "Browser HTTPS is already set up.")
				return err
			}
			err = retryBrowserTrust(command.Context())
			var apiErr *adminapi.Error
			if errors.As(err, &apiErr) && apiErr.Code == adminapi.CodeTrustPending {
				_, err = fmt.Fprintln(command.ErrOrStderr(), browserTrustPendingMessage(runtime.GOOS, status.DefaultBrowserDomain))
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
