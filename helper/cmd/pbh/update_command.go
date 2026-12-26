package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
	"github.com/spf13/cobra"
)

func updateCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "update",
		Short: "Update pbh and what it runs here to the latest (or --to) signed release",
		Long: `Update this host to the newest signed release, the same way the Update button of the console or the admin panel does: the
release is downloaded and verified against the signed release metadata before anything changes, and the
previous version is restored (with the exact error shown) when the new one fails its health check. Shows
the current and the new version and asks to confirm on a terminal; --yes skips the question; --to VERSION takes that signed
release instead (an older one goes back). Needs root (it re-runs itself with sudo).
On a server installation the new server starts beside the serving one, with no gap for users:
  1. the new server's own configuration check with the settings file, before anything changes; going
     back to an older server is refused when a post-deployment migration it predates has run, unless a schema-skew
     check passed for the pair (--schema-skew-ok);
  2. the restore point (UTC) is printed and kept in the status, then pre-deployment migrations only;
  3. the new server starts beside the serving one; requests with the header Paperboat-Route: next reach it
     while it is healthy, and 5%, 25%, 50% of new clients, then all (--steps), each step a proxy reload holding
     2m (--hold): a step moves on only when the new server stayed ready and answered no request with a 5xx;
  4. at 100% the previous server drains and stops; only then the post-deployment migrations run.
A red step sends every request back to the previous server, stops the new one and restores the files.
--force skips the steps; --abort stops a running upgrade. A server build that is not a signed release is rolled out
the same way by pbh apply --server-image REF. PAPERBOAT_UPGRADE_HOLD and PAPERBOAT_UPGRADE_STEPS in the settings file set the defaults.`,
		Example: `  pbh update --to 2026.12.20.0
  pbh update --hold 10m`,
		Args: noArgsUsage("unexpected update arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return updateCommand(cmd.Context(), cmdFlags{cmd}, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	command.Flags().Bool("yes", false, "update without asking")
	command.Flags().String("to", "", "the signed release VERSION to update to (default: the newest on a server's machine, the server's own version on a node; an older one goes back)")
	command.Flags().Bool("abort", false, "server installations: stop the running upgrade; every request goes back to the serving server")
	addUpgradeFlagsC(command)
	return command
}

// updateCommand is `pbh update`: it finds the version to run (wantedVersion, or the one --to names), shows current and
// target, asks on a terminal, then runs the same steps as the console's Update button (updateStepsFor + runUpdate),
// including the rollback. On a server installation the install it runs rolls the new server out beside the serving one
// (containers.UpgradeRequest), and --abort sends a running upgrade's traffic back to the serving server.
func updateCommand(ctx context.Context, src flagSource, out io.Writer) error {
	dir := src.flagValue("state-dir")
	if dir == "" {
		dir = defaultState
	}
	yes := srcBool(src, "yes")
	target := src.flagValue("to")
	abort := srcBool(src, "abort")
	if os.Geteuid() != 0 && dir == defaultState {
		return elevatedHere(ctx, out)
	}
	// What install takes over from this command for a server.
	var install []string
	forwarded := valuesFlags{"state-dir": dir}
	src.visitChanged(func(name, value string) {
		switch name {
		case "hold", "steps", "force", "schema-skew-ok":
			install = append(install, "--"+name+"="+value)
			forwarded[name] = value
		}
	})
	server := containers.ServerInstalled(dir)
	shortStop := src.flagValue("short-stop") == "true"
	if !server && (len(install) > 0 || shortStop || abort) {
		return usage("--abort and the upgrade flags are for a server installation")
	}
	if abort {
		if err := containers.RequestUpgradeAbort(dir); err != nil {
			return withMessage("asking the upgrade to stop failed", err)
		}
		fmt.Fprintln(out, "Asked the running upgrade to stop: every request goes back to the serving server, and the waiting pbh reports the failure.")
		return nil
	}
	var upgrade containers.UpgradeRequest
	if server {
		var err error
		if upgrade, err = upgradeFromFlags(src, pbhSetting); err != nil {
			return err
		}
	}
	feed, err := defaultFeed()
	if err != nil {
		return err
	}
	if target == "" {
		check, cancel := context.WithTimeout(ctx, time.Minute)
		latest, err := wantedVersion(check, feed, dir)
		cancel()
		if err != nil {
			return err
		}
		if latest == version || selfupdate.Newer(version, latest) {
			if len(install) == 0 {
				fmt.Fprintf(out, "pbh %s is up to date.\n", version)
				return nil
			}
			latest = version
		}
		target = latest
	}
	if target == version {
		if len(install) == 0 {
			fmt.Fprintf(out, "pbh %s is already installed.\n", version)
			return nil
		}
		// The server this pbh runs already: apply rolls it out with the flags given, no download.
		if os.Geteuid() != 0 { // apply would re-run pbh update itself; it refuses a custom state directory there
			return commandError("system service requires default state directory")
		}
		return applyCommand(ctx, applyOptions{src: forwarded}, out)
	}
	fmt.Fprintf(out, "Update pbh %s to %s\n", version, target)
	if !yes {
		if !isTerminal(os.Stdin) {
			return commandError("not a terminal: run pbh update --yes to update without asking")
		}
		question := "Update now? The service restarts briefly."
		if server {
			question = "Update now? The new server takes traffic step by step; the serving one keeps serving until then."
		}
		if !askYes(os.Stdin, out, question) {
			fmt.Fprintln(out, "Nothing changed.")
			return nil
		}
	}
	signal.Ignore(syscall.SIGHUP) // a dropped SSH session must not stop a swap or an upgrade half way
	if exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", updateUnit).Run() == nil {
		return commandError("an update is already running; wait for it to finish")
	}
	// The server leads the update of every machine. Flags that tune the rollout, and an older version, are for this machine alone.
	if server && len(install) == 0 && selfupdate.Newer(target, version) {
		if reached, err := startInstallationUpdate(ctx, dir, target, shortStop, out); reached || err != nil {
			return err
		}
		fmt.Fprintln(out, "The server does not answer, so only this machine is updated now. Update the regions in the admin panel under Settings, Updates after that.")
	}
	if shortStop {
		install = append(install, "--short-stop")
	}
	unlock, err := beginUpdate(dir)
	if err != nil {
		return err
	}
	defer unlock()
	u := unfinishedUpdate{To: target, Args: append(installArgs(dir), install...), Limit: installReleaseTimeout + upgrade.Duration()}
	steps, err := updateStepsFor(feed, dir, u, func(state, detail, reference string) {
		if reference != "" {
			reference = "(support reference " + reference + ")"
		}
		fmt.Fprintf(out, "update %s: %s %s %s\n", target, state, detail, reference)
	})
	if err != nil {
		return err
	}
	if err := runUpdate(ctx, steps); err != nil {
		return withMessage("the update did not finish; the failed step above says why", err)
	}
	return nil
}

// askYes asks question; only y or yes is a yes.
func askYes(in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question+" [y/N] ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	answer = strings.TrimSpace(answer)
	return answer == "y" || answer == "Y" || answer == "yes"
}

// isTerminal is true for a terminal, not for any character device: cron, systemd and `go test` hand programs /dev/null,
// which is one too, and a prompt there reads end of file.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}
