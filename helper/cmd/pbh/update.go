package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tufroot"
	"github.com/spf13/cobra"
)

// updateUnit is the transient systemd unit an update runs in: it outlives the service restart the update causes.
const updateUnit = "paperboat-selfhost-update"

// updateSteps are the parts of an update that touch the network and the host; runUpdate orders them.
type updateSteps struct {
	report   func(state, detail, supportReference string)
	download func(ctx context.Context) (bundle string, err error)
	verify   func(ctx context.Context, bundle string) error
	extract  func(bundle string) (binary string, err error)
	backup   func() (restore func() error, err error)
	install  func(ctx context.Context, binary string) error // swaps in the new pbh and runs its health-checked install
	settled  func(succeeded bool) error                     // nothing is left to go back from
	clean    func()                                         // frees the room the download takes
}

// errNotSwapped is an install that failed before it changed anything: the service runs on, and there is nothing to restore.
var errNotSwapped = errors.New("the new version could not be written")

const servesUnfinished = "the new version serves, but its upgrade did not finish; nothing was rolled back. Fix what the error says and run pbh apply, or update to a newer release"

// runUpdate downloads and verifies the release before changing anything; swaps keeping the old version; and
// restores it when the new one fails its health check. Every step and the exact failure reach the console/admin.
func runUpdate(ctx context.Context, s updateSteps) error {
	fail := func(state, step string, err error) error {
		// The invocation's own reference, so one failed update has one: here, in the console and in the error report.
		reference := cmp.Or(reporting.SupportReference(ctx), supportref.New())
		s.report(state, fmt.Sprintf("%s: %v", step, err), reference)
		return fmt.Errorf("%s (support reference %s): %w", step, reference, err)
	}
	defer s.clean()
	s.report("downloading", "", "")
	bundle, err := s.download(ctx)
	if err != nil {
		return fail("failed", "download", err)
	}
	s.report("verifying", "", "")
	if err := s.verify(ctx, bundle); err != nil {
		if errors.Is(err, selfupdate.ErrFetch) { // nothing was verified either way
			return fail("failed", "check the release; nothing was changed", err)
		}
		return fail("failed", "signature verification refused the release; nothing was changed", err)
	}
	binary, err := s.extract(bundle)
	if err != nil {
		return fail("failed", "unpack the release; nothing was changed", err)
	}
	s.report("swapping", "", "")
	restore, err := s.backup()
	if err != nil {
		return fail("failed", "keep the current version; nothing was changed", err)
	}
	s.report("checking", "", "")
	if err := s.install(ctx, binary); err != nil {
		if errors.Is(err, errServed) { // the new server took every request; the previous files would roll it back
			return fail("failed", servesUnfinished, errors.Join(err, s.settled(false)))
		}
		if errors.Is(err, errNotSwapped) {
			return fail("failed", "install the new version; nothing was changed", errors.Join(err, s.settled(false)))
		}
		s.clean() // restoring needs room, and the disk may be what is full
		if restoreErr := restore(); restoreErr != nil {
			return fail("failed", "the new version failed and restoring the previous one failed too", errors.Join(err, restoreErr))
		}
		return fail("rolled_back", "the new version failed its health check; the previous version runs again", err)
	}
	if err := s.settled(true); err != nil { // pbh settles it once more; until then it may not count as done
		return fail("failed", "the new version runs, but this could not be noted on disk; pbh tries again by itself", err)
	}
	s.report("succeeded", "", "")
	return nil
}

func updateApplyCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "update-apply",
		Short: "Run the update an Update button asked for (the service starts this)",
		Long: `Run the update the console or the admin panel requested for this node, reporting each step to it. The service starts this in
its own systemd unit; run pbh update to update by hand.`,
		Example: "  pbh update-apply --request REQUEST --to VERSION",
		Args:    noArgsUsage("unexpected update-apply arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			request, _ := cmd.Flags().GetString("request")
			target, _ := cmd.Flags().GetString("to")
			hours, _ := cmd.Flags().GetInt("way-back-hours")
			return updateApply(cmd.Context(), updateApplyOptions{dir: dir, request: request, target: target, wayBack: time.Duration(min(max(hours, 0), maxWayBackHours)) * time.Hour}, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	command.Flags().String("request", "", "update request id")
	command.Flags().String("to", "", "release version")
	command.Flags().Int("way-back-hours", 0, "how long the server may take this update back")
	_ = command.Flags().MarkHidden("way-back-hours")
	return command
}

type updateApplyOptions struct {
	dir, request, target string
	wayBack              time.Duration
}

// updateApply runs one requested update (pbh update-apply, inside updateUnit).
func updateApply(ctx context.Context, o updateApplyOptions, out io.Writer) error {
	dir, request, target := o.dir, o.request, o.target
	if dir == "" {
		dir = defaultState
	}
	if request == "" || target == "" {
		return usage("usage: pbh update-apply --request ID --to VERSION")
	}
	node, err := containers.OpenUpdateNode(dir)
	if err != nil {
		return err
	}
	report := requestReport(node, request, target, out)
	unlock, err := beginUpdate(dir)
	if err != nil {
		report("failed", err.Error(), supportref.New())
		return err
	}
	defer unlock()
	if target == version { // a try before this one got that far
		report("succeeded", "", "")
		return nil
	}
	if err := serverMayAsk(dir, target, time.Now()); err != nil {
		report("failed", err.Error(), supportref.New())
		return err
	}
	feed, err := defaultFeed()
	if err != nil {
		return err
	}
	steps, err := updateStepsFor(feed, dir, unfinishedUpdate{To: target, Request: request, WayBack: o.wayBack, Args: installArgs(dir), Limit: installReleaseTimeout}, report)
	if err != nil {
		return err
	}
	return runUpdate(ctx, steps)
}

// requestReport tells the server that asked for an update how it goes.
func requestReport(node *containers.UpdateNode, request, target string, out io.Writer) func(state, detail, reference string) {
	return func(state, detail, reference string) {
		fmt.Fprintf(out, "update %s: %s %s %s\n", target, state, detail, reference)
		report, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := node.Report(report, request, state, detail, reference); err != nil {
			fmt.Fprintf(out, "update %s: reporting %s failed: %s\n", target, state, shown(err))
		}
	}
}

// wayBack is the update a server asked this machine for last: until then the same server may take it back, because the update of
// the other machines of the region failed.
type wayBack struct {
	From  string    `json:"from"`
	To    string    `json:"to"`
	Until time.Time `json:"until"`
}

// maxWayBackHours bounds what a server may name with the update: about 40 nodes at the longest hold, one after the other.
const maxWayBackHours = 90 * 24

func wayBackFile(dir string) string { return filepath.Join(dir, "update", "way-back.json") }

// serverMayAsk refuses a version that a server must not choose: every old release stays signed, so a server in the wrong hands could
// otherwise bring back one with a known hole. Going up is always fine; going down only takes this server's own last update back.
// The person at the machine goes to any version with pbh update --to.
func serverMayAsk(dir, target string, now time.Time) error {
	if releaseindex.IsVersion(target) && selfupdate.Newer(target, version) {
		return nil
	}
	var last wayBack
	data, err := os.ReadFile(wayBackFile(dir))
	if err == nil && json.Unmarshal(data, &last) == nil && releaseindex.IsVersion(target) && last.From == target && last.To == version && now.Before(last.Until) {
		return nil
	}
	return commandError(fmt.Sprintf("the server asked for version %s, but this machine runs %s and a server can only ask for a newer one; nothing was changed. To go there anyway, run pbh update --to %s on this machine", installation.Line(target, 40), version, installation.Line(target, 40)))
}

// keepWayBack notes an update that a server asked for; after going back there is no further way back.
func keepWayBack(dir, from, target string, until time.Time) error {
	if !selfupdate.Newer(target, from) {
		if err := os.Remove(wayBackFile(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(wayBack{From: from, To: target, Until: until.UTC()})
	if err != nil {
		return err
	}
	return containers.WritePrivateFile(wayBackFile(dir), data)
}

// releaseFeed is where signed release metadata comes from: Paperboat's own release address, built into pbh. A server never
// hands out releases; it only names the version it wants.
type releaseFeed struct {
	url     string // …/tuf
	channel string // releaseindex.ChannelStable or ChannelNext
	client  *http.Client
}

func defaultFeed() (releaseFeed, error) {
	if !strings.HasPrefix(defaultReleaseURL, "https://") || !strings.HasSuffix(defaultReleaseURL, "/tuf") {
		return releaseFeed{}, commandError("this pbh has no release address; install pbh with the release installer")
	}
	channel := pbhSetting(installation.ReleaseChannel)
	switch channel {
	case "":
		channel = releaseindex.ChannelStable
	case releaseindex.ChannelStable, releaseindex.ChannelNext:
	default:
		return releaseFeed{}, commandError(installation.ReleaseChannel + " must be stable or next")
	}
	return releaseFeed{url: defaultReleaseURL, channel: channel, client: &http.Client{Timeout: time.Minute}}, nil
}

// wantedVersion is the version `pbh update` goes to when none is named: the newest signed one on a server's own machine, and
// the version its server runs on a node.
func wantedVersion(ctx context.Context, feed releaseFeed, dir string) (string, error) {
	_, joined := containers.LoadMachine(dir)
	if containers.ServerInstalled(dir) || errors.Is(joined, os.ErrNotExist) && pbhSetting(installation.PartsHere) != "" { // or a database alone, which has no server to ask
		latest, err := selfupdate.Latest(ctx, feed.url, tufroot.TrustedRoot, filepath.Join(dir, "update", "tuf"), runtime.GOARCH, feed.channel, feed.client)
		if err != nil {
			return "", withMessage("could not find the latest signed release; check this host's network and retry", err)
		}
		return latest, nil
	}
	var wanted string
	if m, err := containers.LoadMachine(dir); err == nil {
		wanted, err = m.ServerVersion(ctx, dir)
		if err != nil {
			return "", withMessage("could not ask "+m.ServerURL+" for its version; check the network, or name one with --to", err)
		}
		return releaseWanted(wanted)
	}
	node, err := containers.OpenUpdateNode(dir)
	if err != nil {
		return "", withMessage("this node is not added yet: add it in the console (Network, your region, Add node) or the admin panel (Regions, the region, Add node), then run pbh update again", err)
	}
	wanted, err = node.ServerVersion(ctx)
	if err != nil {
		return "", withMessage("could not ask this node's server for its version; check the network, or name one with --to", err)
	}
	return releaseWanted(wanted)
}

func releaseWanted(version string) (string, error) {
	if !releaseindex.IsVersion(version) {
		return "", commandError("this node's server names no release version; name one with --to")
	}
	return version, nil
}

// updateStepsFor is the one update path: update-apply (the console's Update button), update-task and `pbh update` run it. report
// receives each step; the caller decides where it goes.
func updateStepsFor(feed releaseFeed, dir string, u unfinishedUpdate, report func(state, detail, reference string)) (updateSteps, error) {
	steps, err := updateStepsIn(feed, filepath.Join(dir, "update"), u.To)
	u.From = version
	steps.report = report
	steps.backup = func() (func() error, error) {
		files, err := installedFiles(dir)
		if err != nil {
			return nil, err
		}
		return func() error { return restorePrevious(dir) }, keepInstallation(dir, u, files)
	}
	steps.install = func(ctx context.Context, binary string) error { return installRelease(ctx, binary, u) }
	steps.settled = func(succeeded bool) error {
		if succeeded {
			return u.succeeded(dir)
		}
		return forgetUpdate(dir)
	}
	return steps, err
}

// updateStepsIn are the steps that fetch and check a release in work, and change nothing else.
func updateStepsIn(feed releaseFeed, work, target string) (updateSteps, error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return updateSteps{}, err
	}
	arch := runtime.GOARCH
	path, unpacked := filepath.Join(work, "bundle.tar.gz"), filepath.Join(work, "release")
	return updateSteps{
		clean: func() { _ = errors.Join(os.Remove(path), os.RemoveAll(unpacked)) },
		download: func(ctx context.Context) (string, error) {
			signed, err := selfupdate.Target(ctx, feed.url, tufroot.TrustedRoot, filepath.Join(work, "tuf"), target, arch, feed.channel, feed.client)
			if err != nil {
				return "", err
			}
			// The signed URL is a GitHub release asset, which redirects to its storage host: follow HTTPS redirects
			// (the request carries no credentials; Verify checks the bytes against the signed target).
			client := &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || len(via) > 5 {
					return errors.New("the release download redirected to a non-HTTPS or too-long chain")
				}
				return nil
			}}
			return path, downloadBundle(ctx, client, signed.URL, path)
		},
		verify: func(ctx context.Context, bundle string) error {
			return selfupdate.Verify(ctx, feed.url, tufroot.TrustedRoot, filepath.Join(work, "tuf"), target, arch, feed.channel, bundle, feed.client)
		},
		extract: func(bundle string) (string, error) { return extractPBH(bundle, unpacked, target) },
	}, nil
}

func downloadBundle(ctx context.Context, client *http.Client, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered HTTP %d for the release", response.StatusCode)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, io.LimitReader(response.Body, 128<<20))
	return errors.Join(err, file.Close())
}

// extractPBH unpacks only the package's own members (as install.sh does) and returns the pbh binary; version's image list lies
// beside it.
func extractPBH(bundle, dest, version string) (string, error) {
	if err := os.RemoveAll(dest); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", err
	}
	file, err := os.Open(bundle)
	if err != nil {
		return "", err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	archive := tar.NewReader(gz)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		switch header.Name {
		case "pbh", "LICENSE", "tailscale.LICENSE", "manifest.json", releaseindex.ImagesFile:
		default:
			return "", fmt.Errorf("unexpected package member %q", header.Name)
		}
		if header.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("package member %q is not a regular file", header.Name)
		}
		out, err := os.OpenFile(filepath.Join(dest, header.Name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(out, io.LimitReader(archive, 256<<20))
		if err = errors.Join(err, out.Close()); err != nil {
			return "", err
		}
	}
	binary := filepath.Join(dest, "pbh")
	if _, err := os.Stat(binary); err != nil {
		return "", errors.New("the release package has no pbh")
	}
	list, err := os.ReadFile(filepath.Join(dest, releaseindex.ImagesFile))
	if err != nil {
		return "", errors.New("the release package has no image list")
	}
	if _, err := releaseindex.ParseImages(list, version); err != nil {
		return "", err
	}
	return binary, nil
}

// installedFiles are what an update changes and a rollback puts back, together: the pbh executables and their image list, the
// service unit, the image choice, the installation config, the server's settings, and the edge's store (the old image must read it).
func installedFiles(dir string) ([]string, error) {
	files := []string{filepath.Join(defaultBinaries, "pbh"), releaseImagesFile, "/usr/local/bin/pbh", "/etc/systemd/system/paperboat-selfhost.service",
		filepath.Join(dir, "images.json"), filepath.Join(dir, "selfhost.json"), filepath.Join(dir, "state", "state.json"),
		filepath.Join(dir, containers.ServerConfigFile), containers.ServerEnvFile(dir)}
	secrets, err := os.ReadDir(containers.ServerSecretsDir(dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, secret := range secrets {
		files = append(files, filepath.Join(containers.ServerSecretsDir(dir), secret.Name()))
	}
	return files, nil
}

type stagedFile struct {
	path string
	data []byte
	mode os.FileMode
}

// stageFiles writes every file beside its place, down to the disk; swap then moves them there. Only the writing needs room on the disk:
// when it fails, nothing changed and nothing is left over.
func stageFiles(files []stagedFile) (swap func() error, err error) {
	const suffix = ".update-new"
	discard := func() {
		for _, file := range files {
			_ = os.Remove(file.path + suffix)
		}
	}
	for _, file := range files {
		staged, err := os.OpenFile(file.path+suffix, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, file.mode)
		if err == nil {
			_, err = staged.Write(file.data)
			err = errors.Join(err, staged.Sync(), staged.Close())
		}
		if err != nil {
			discard()
			return nil, err
		}
	}
	return func() error {
		defer discard()
		for _, file := range files {
			if err := os.Rename(file.path+suffix, file.path); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// installArgs is the command by which a new pbh takes an existing installation over.
func installArgs(dir string) []string {
	if _, err := containers.LoadMachine(dir); err == nil || containers.ServerInstalled(dir) || pbhSetting(installation.PartsHere) != "" { // it runs from the settings file
		return []string{"apply", "--unattended"}
	}
	return []string{"install"}
}

// installRelease swaps in the new pbh and its image list, and lets it take the installation over.
func installRelease(ctx context.Context, binary string, u unfinishedUpdate) error {
	if err := placeRelease(binary); err != nil {
		return err
	}
	return takeOver(ctx, u.Args, u.Limit)
}

// takeOver runs args (installArgs) with the installed pbh over the existing installation, which upgrades the images and waits until
// every component is ready again (its own failure restores the previous images).
func takeOver(ctx context.Context, args []string, timeout time.Duration) error {
	install, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Its progress (a server's restore point and upgrade steps) is shown as it comes, and kept for the error.
	var output bytes.Buffer
	if noTelemetry {
		args = append(slices.Clone(args), noTelemetryFlag)
	}
	cmd := exec.CommandContext(install, filepath.Join(defaultBinaries, "pbh"), args...)
	cmd.Stdout = io.MultiWriter(os.Stdout, &output)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == servedExitCode {
			err = errServed
		}
		return fmt.Errorf("pbh %s: %w: %s", args[0], err, lastLine(output.String()))
	}
	if err := exec.CommandContext(install, "systemctl", "is-active", "--quiet", "paperboat-selfhost.service").Run(); err != nil {
		return errors.New("the service is not running after the update")
	}
	return nil
}

// placeRelease puts an extracted release's pbh and its image list in place of this one's: errNotSwapped when they do not fit on the disk.
func placeRelease(binary string) error {
	data, err := os.ReadFile(binary)
	if err != nil {
		return err
	}
	list, err := os.ReadFile(filepath.Join(filepath.Dir(binary), releaseindex.ImagesFile))
	if err != nil {
		return err
	}
	swap, err := stageFiles([]stagedFile{{filepath.Join(defaultBinaries, "pbh"), data, 0o755}, {"/usr/local/bin/pbh", data, 0o755}, {releaseImagesFile, list, 0o644}})
	if err != nil {
		return fmt.Errorf("%w: %w", errNotSwapped, err)
	}
	return swap()
}

func lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return lines[len(lines)-1]
}

// checkFailures prints a failed update check once an hour, not once a minute; the update-floor refusal (the one that needs
// an operator) is its own kind, so a transient failure printed before it never hides it.
type checkFailures struct{ last map[bool]time.Time }

func (f *checkFailures) due(err error, now time.Time) bool {
	floor := errors.Is(err, containers.ErrUpdateRequired)
	if last, ok := f.last[floor]; ok && now.Sub(last) <= time.Hour {
		return false
	}
	if f.last == nil {
		f.last = map[bool]time.Time{}
	}
	f.last[floor] = now
	return true
}

// managedUsage is this machine's usage when Paperboat runs it. A self-hosted machine reports none: it is its owner's.
func managedUsage(dir string, sampler *nodemetrics.HostSampler, out io.Writer) *nodemetrics.HostUsage {
	if !selfhost.ClaimedGlobal(dir) {
		return nil
	}
	usage, err := sampler.Sample()
	if err != nil {
		fmt.Fprintf(out, "machine usage could not be read: %s\n", shown(err))
		return nil
	}
	return &usage
}

// followRun runs what the owner of this server chose in the console (roles wakes the supervisor), and does this host's part of a
// port check that is asked for.
func followRun(ctx context.Context, dir string, node *containers.UpdateNode, run containers.ServerRun, roles chan<- struct{}, out io.Writer) {
	changed, err := selfhost.SetRoles(dir, run.Tunnels, run.Relay)
	if err != nil {
		fmt.Fprintf(out, "changing what this node runs failed; trying again in a minute: %s\n", err)
	}
	if changed {
		fmt.Fprintf(out, "this node now runs: tunnels %s, relay %s\n", onOff(run.Tunnels), onOff(run.Relay))
		select {
		case roles <- struct{}{}:
		default:
		}
	}
	if !run.CheckPorts {
		return
	}
	if err := reportPorts(ctx, dir, node, run.Tunnels); err != nil {
		fmt.Fprintf(out, "port check failed: %s\n", shown(err))
	}
}

// followUsageKey renews the key the edge signs its usage reports with: it makes a new one when the server asks, sends it with the next
// check-in, and restarts the edge on it once the server has stored it. Whatever fails is tried again at the next check-in.
func followUsageKey(dir string, answer containers.UsageKeyAnswer, roles chan<- struct{}, out io.Writer) {
	if answer.Renew {
		if err := selfhost.PrepareUsageKey(dir); err != nil {
			fmt.Fprintf(out, "making a new usage key failed; trying again in a minute: %s\n", err)
		}
		return
	}
	if err := selfhost.UseUsageKey(dir, answer.ID, answer.PublicKey); err != nil {
		fmt.Fprintf(out, "changing the usage key failed; trying again in a minute: %s\n", err)
		return
	}
	fmt.Fprintln(out, "the usage key was renewed; the edge restarts with it")
	select {
	case roles <- struct{}{}:
	default:
	}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// updateLoop is pbh's check-in: every minute it reports its version, starts an update an operator asked for and follows
// what its owner wants it to run.
// No inbound connection: the node asks. An update that stopped (pbh restarted, the host rebooted) is reported failed.
func updateLoop(ctx context.Context, dir string, out io.Writer, roles chan<- struct{}) {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	var failures checkFailures
	var sampler nodemetrics.HostSampler
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		timer.Reset(time.Minute)
		node, err := containers.OpenUpdateNode(dir)
		if err != nil {
			timer.Reset(5 * time.Second) // not claimed yet: whoever is adding it is waiting for its first report
			continue
		}
		check, cancel := context.WithTimeout(ctx, 15*time.Second)
		answer, err := node.Check(check, installedVersion(dir), managedUsage(dir, &sampler, out))
		cancel()
		if err != nil && failures.due(err, time.Now()) {
			fmt.Fprintf(out, "update check failed: %s\n", shown(err))
		}
		if err == nil && answer.Run != nil {
			followRun(ctx, dir, node, *answer.Run, roles, out)
		}
		request := answer.Update
		if err == nil && request == nil && answer.UsageKey != nil { // not while an update replaces the edge
			followUsageKey(dir, *answer.UsageKey, roles, out)
		}
		if err != nil || request == nil {
			continue
		}
		if u, err := readUnfinished(dir); err != nil || u != nil {
			continue // whatever ends it reports it
		}
		if request.State == "requested" {
			start := exec.CommandContext(ctx, "systemd-run", "--unit="+updateUnit, "--collect", "--quiet",
				filepath.Join(defaultBinaries, "pbh"), "update-apply", "--state-dir", dir, "--request", request.ID, "--to", request.TargetVersion, "--way-back-hours", strconv.Itoa(request.WayBackHours))
			if output, err := start.CombinedOutput(); err != nil {
				reference := supportref.New()
				_ = node.Report(ctx, request.ID, "failed", "start the update: "+lastLine(string(output)), reference)
			}
			continue
		}
		if exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", updateUnit).Run() != nil {
			_ = node.Report(ctx, request.ID, "failed", "the update stopped before it finished (pbh restarted or the host rebooted); start the update again in the console or the admin panel", supportref.New())
		}
	}
}
