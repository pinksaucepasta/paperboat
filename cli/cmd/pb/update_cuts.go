package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// updateCuts says which connections from this computer an update started now ends, "" when none: the daemon that carries
// them restarts. What does not end is left out: connections to this computer, and terminals and execs, which attach again.
// A daemon that does not answer carries none.
func updateCuts(ctx context.Context) string {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return ""
	}
	client, err := localapi.NewClient(paths.SocketPath, updateDaemonSnapshotTimeout)
	if err != nil {
		return ""
	}
	open, err := client.OpenConnections(ctx)
	if err != nil {
		return ""
	}
	return updateCutsText(open)
}

func updateCutsText(open localapi.OpenConnections) string {
	var parts []string
	if open.SSH > 0 {
		parts = append(parts, fmt.Sprintf("%d pb ssh connection%s", open.SSH, plural(open.SSH)))
	}
	if open.Forwards > 0 {
		parts = append(parts, fmt.Sprintf("%d private connection%s", open.Forwards, plural(open.Forwards)))
	}
	if len(parts) == 0 {
		return ""
	}
	return "This ends " + strings.Join(parts, " and ") + " from this computer."
}

// confirmUpdateCuts asks before an update that ends connections, and only then. Nobody to ask (a script): the update goes
// ahead as it always did and says what it ends.
func confirmUpdateCuts(command *cobra.Command, fromFile bool, cuts func(context.Context) string) error {
	text := cuts(command.Context())
	if text == "" {
		return nil
	}
	if !fromFile {
		ctx, cancel := context.WithTimeout(command.Context(), 30*time.Second)
		defer cancel()
		// Nothing to install ends nothing. A failed check is the update's own to report.
		if latest, err := updateDependenciesOf(ctx).releaseVersion(ctx); err == nil && (latest == "" || latest == buildinfo.Version) {
			return nil
		}
	}
	yes, _ := command.Flags().GetBool("yes")
	if !yes && (askedInHome(command) || canAsk(command)) {
		return confirmOr(command, text+" Update now?", confirmationNeeded)
	}
	if !updateJSON(command) {
		fmt.Fprintln(command.ErrOrStderr(), text)
	}
	return nil
}
