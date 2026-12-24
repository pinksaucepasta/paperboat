package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
)

// updateCommand is `pbh update`: it finds the version to run (wantedVersion, or the one --to names), shows current → target,
// asks on a terminal, then runs the same steps as the console's Update button (updateStepsFor + runUpdate), including
// the rollback. On a server installation the install it runs rolls the new server out beside the serving one
// (containers.UpgradeRequest); --server-image names a build that is not a signed release, and --abort sends a
// running upgrade's traffic back to the serving server.
func updateCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	dir := fs.String("state-dir", defaultState, "installation state directory")
	yes := fs.Bool("yes", false, "update without asking")
	target := fs.String("to", "", "the signed release VERSION to update to (default: the newest on a server's machine, the server's own version on a node; an older one goes back)")
	serverImage := fs.String("server-image", "", "server installations: roll out this server image (NAME@sha256:…), a build that is not a signed release")
	abort := fs.Bool("abort", false, "server installations: stop the running upgrade; every request goes back to the serving server")
	addUpgradeFlags(fs)
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected update arguments")
	}
	if os.Geteuid() != 0 && *dir == defaultState {
		return elevated(ctx, append([]string{"update"}, args...), out)
	}
	// What install takes over from this command for a server.
	var install []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "hold", "steps", "force", "schema-skew-ok":
			install = append(install, "--"+f.Name+"="+f.Value.String())
		}
	})
	server := containers.ServerInstalled(*dir)
	shortStop := fs.Lookup("short-stop").Value.String() == "true"
	if !server && (len(install) > 0 || shortStop || *serverImage != "" || *abort) {
		return usage("--server-image, --abort and the upgrade flags are for a server installation")
	}
	if *abort {
		if err := containers.RequestUpgradeAbort(*dir); err != nil {
			return withMessage("asking the upgrade to stop failed", err)
		}
		fmt.Fprintln(out, "Asked the running upgrade to stop: every request goes back to the serving server, and the waiting pbh reports the failure.")
		return nil
	}
	signal.Ignore(syscall.SIGHUP) // a dropped SSH session must not stop a swap or an upgrade half way
	if *serverImage != "" {
		if *target != "" {
			return usage("give --to or --server-image, not both")
		}
		return run(ctx, append([]string{"apply", "--state-dir", *dir, "--server-image", *serverImage}, install...), out)
	}
	var upgrade containers.UpgradeRequest
	if server {
		var err error
		if upgrade, err = upgradeFromFlags(fs, pbhSetting); err != nil {
			return err
		}
	}
	feed, err := defaultFeed()
	if err != nil {
		return err
	}
	if *target == "" {
		check, cancel := context.WithTimeout(ctx, time.Minute)
		latest, err := wantedVersion(check, feed, *dir)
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
		*target = latest
	}
	if *target == version {
		if len(install) == 0 {
			fmt.Fprintf(out, "pbh %s is already installed.\n", version)
			return nil
		}
		// The server this pbh runs already: apply rolls it out with the flags given, no download.
		return run(ctx, append([]string{"apply", "--state-dir", *dir}, install...), out)
	}
	fmt.Fprintf(out, "Update pbh %s to %s\n", version, *target)
	if !*yes {
		if !isTerminal(os.Stdin) {
			return commandError("not a terminal: run pbh update --yes to update without asking")
		}
		prompt := "Update now? The service restarts briefly. [y/N] "
		if server {
			prompt = "Update now? The new server takes traffic step by step; the serving one keeps serving until then. [y/N] "
		}
		fmt.Fprint(out, prompt)
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if answer = answer[:max(0, len(answer)-1)]; answer != "y" && answer != "Y" && answer != "yes" {
			fmt.Fprintln(out, "Nothing changed.")
			return nil
		}
	}
	if exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", updateUnit).Run() == nil {
		return commandError("an update is already running (started from the dashboard); wait for it to finish")
	}
	// The server leads the update of every machine. Flags that tune the rollout, and an older version, are for this machine alone.
	if server && len(install) == 0 && selfupdate.Newer(*target, version) {
		if reached, err := startInstallationUpdate(ctx, *dir, *target, shortStop, out); reached || err != nil {
			return err
		}
		fmt.Fprintln(out, "The server does not answer, so only this machine is updated now. Update the regions on the Updates page of the admin panel after that.")
	}
	if shortStop {
		install = append(install, "--short-stop")
	}
	unlock, err := beginUpdate(*dir)
	if err != nil {
		return err
	}
	defer unlock()
	u := unfinishedUpdate{To: *target, Args: append(installArgs(*dir), install...), Limit: installReleaseTimeout + upgrade.Duration()}
	steps, err := updateStepsFor(feed, *dir, u, func(state, detail, reference string) {
		fmt.Fprintf(out, "update %s: %s %s %s\n", *target, state, detail, reference)
	})
	if err != nil {
		return err
	}
	if err := runUpdate(ctx, steps); err != nil {
		return withMessage("the update did not finish; the step lines above give the exact error and the previous version is restored when it had started", err)
	}
	return nil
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
