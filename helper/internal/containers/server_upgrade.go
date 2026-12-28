package containers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// An upgrade rolls a server installation's new files out beside the serving server, on the same database, with no
// gap for users (prior art: the Compose rollout and release canary it replaced; Teleport's
// halt-on-error rollout, ~/ref/teleport/lib/autoupdate/rollout/strategy_haltonerror.go:147-195):
//  1. pre-deployment migrations only: the serving server runs beside them;
//  2. the new server starts in the other slot (serverSlots) and must answer /readyz;
//  3. traffic steps through the proxy, each a config reload with no restart: from the start, every request with
//     NextServerHeader (a probe device) while the new server is healthy, and Steps[0]% of new clients; then each
//     further share, then 100%. Each step holds for Hold and is green only
//     if the new server ran and answered /readyz at every check and answered no request with a 5xx (hold);
//  4. green at 100%: the new slot serves, the old server hands over its background workers (SIGUSR1), drains its open
//     connections and stops;
//  5. only then the post-deployment migrations.
// With the same image only the settings changed: step 3 is every request at once, and nobody waits for the old server's connections.
// A red step, an abort request (pbh update --abort) or a stop of the service sends every request back to the old
// server and stops the new one; only pre-deployment migrations ran, which the old server runs beside. Force skips the
// steps: the new server takes every request once it is ready.

// UpgradeRequest is what install asks of the next upgrade (server/upgrade.json); the service takes it once.
type UpgradeRequest struct {
	Force bool `json:"force,omitempty"`
	// Stop stops the serving server before the new one starts, on a machine without room for two. It comes back when the new one fails.
	Stop  bool          `json:"stop,omitempty"`
	Hold  time.Duration `json:"hold"`
	Steps []int         `json:"steps"` // percent of new clients, increasing, each 1 to 99; 100 always follows
}

// DefaultUpgrade is the rollout without flags: 5%, 25%, 50%, then 100%, two minutes each.
var DefaultUpgrade = UpgradeRequest{Hold: 2 * time.Minute, Steps: []int{5, 25, 50}}

// Validate bounds the request.
func (r UpgradeRequest) Validate() error {
	if r.Hold < time.Second || r.Hold > 24*time.Hour {
		return errors.New("the hold per step must be between 1s and 24h")
	}
	if len(r.Steps) > 10 {
		return errors.New("give at most 10 traffic steps")
	}
	for i, share := range r.Steps {
		if share < 1 || share > 99 || i > 0 && share <= r.Steps[i-1] {
			return errors.New("traffic steps are increasing percentages from 1 to 99, such as 5,25,50 (100 always follows)")
		}
	}
	return nil
}

// Duration is the longest the traffic steps take.
func (r UpgradeRequest) Duration() time.Duration {
	if r.Stop {
		return r.Hold
	}
	if r.Force {
		return 0
	}
	return time.Duration(len(r.Steps)+1) * r.Hold
}

func upgradeRequestPath(dir string) string { return filepath.Join(dir, "server", "upgrade.json") }

func upgradeAbortPath(dir string) string { return filepath.Join(dir, "server", "upgrade-abort") }

// WriteUpgradeRequest stores r for the service's next upgrade.
func WriteUpgradeRequest(dir string, r UpgradeRequest) error {
	if err := r.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_ = os.Remove(upgradeAbortPath(dir)) // an abort of an earlier upgrade must not stop this one
	return WritePrivateFile(upgradeRequestPath(dir), data)
}

// RemoveUpgradeRequest drops a request the service did not take (install failed before it started).
func RemoveUpgradeRequest(dir string) error {
	if err := os.Remove(upgradeRequestPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RequestUpgradeAbort asks a running upgrade to send every request back to the serving server.
func RequestUpgradeAbort(dir string) error {
	return WritePrivateFile(upgradeAbortPath(dir), []byte("abort\n"))
}

// takeUpgradeRequest returns the stored request, or the default without one, and removes it.
func takeUpgradeRequest(dir string) UpgradeRequest {
	r := DefaultUpgrade
	data, err := readPrivateFile(upgradeRequestPath(dir), 4<<10)
	_ = os.Remove(upgradeRequestPath(dir))
	var stored UpgradeRequest
	if err == nil && json.Unmarshal(data, &stored) == nil && stored.Validate() == nil {
		r = stored
	}
	return r
}

// Upgrade timing; variables so tests run fast.
var (
	upgradeTick        = 5 * time.Second
	ServerDrainTimeout = 10*time.Minute + 30*time.Second // the proxy keeps an open stream to a dropped upstream for 10 min
)

func (s *serverRuntime) upgrade(ctx context.Context) error {
	req := takeUpgradeRequest(s.dir) // an abort sent before this point counts: WriteUpgradeRequest cleared older ones
	next, image := otherSlot(s.slot), s.c.Images.Server
	// What serves decides, not the files: they may name a version that was never watched.
	serving, _, err := inspectContainer(ctx, slotContainer(s.owner, s.slot))
	if err != nil {
		return err
	}
	sameImage := serving.Image == image
	if sameImage {
		req.Hold, req.Steps = 0, nil
	}
	name := slotContainer(s.owner, next)
	progress := func(detail string) {
		fmt.Fprintln(s.out, "Upgrade:", detail)
		s.status("upgrading", image, detail)
	}
	if err := stopOwned(ctx, name, s.owner, serverStopSeconds); err != nil {
		return err
	}
	s.markRestorePoint()
	progress("pre-deployment migrations")
	if err := s.migrate(ctx, true); err != nil {
		return err
	}
	if err := s.aborted(); err != nil {
		return err
	}
	if req.Stop {
		return s.replace(ctx, next, req.Hold, sameImage, progress)
	}
	progress("starting the new server beside the serving one")
	if err := s.startServer(ctx, next); err != nil {
		return errors.Join(err, s.rollBack(name))
	}
	// One count for the whole rollout: any 5xx from the new server, in any step or between two, is red.
	base, err := serverErrors(ctx, s.address(next))
	if err != nil {
		return errors.Join(fmt.Errorf("read the new server's request counts: %w", err), s.rollBack(name))
	}
	steps := append(append([]int{}, req.Steps...), 100)
	if req.Force {
		steps = []int{100}
	}
	key := strconv.FormatInt(time.Now().UnixNano(), 36)
	for _, share := range steps {
		route := serverRoute{Serving: s.address(s.slot), Candidate: s.address(next), Share: share, Key: key}
		what := fmt.Sprintf("%d%% of new clients and requests asking for it", share)
		if share == 100 {
			route, what = serverRoute{Serving: s.address(next)}, "every request"
		}
		progress(what + " on the new server" + holding(req.Hold))
		err := s.aborted()
		if err == nil {
			err = s.route(ctx, route, false)
		}
		if err == nil && !req.Force {
			err = s.hold(ctx, next, req.Hold, base, true)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("%s on the new server: %w; every request went back to the previous server", what, err), s.rollBack(name))
		}
	}
	return s.promote(ctx, next, sameImage, progress)
}

func holding(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return ", holding " + d.String()
}

// stoppedPath marks a serving server that an upgrade stopped before the new one took over (replace). It holds the slot, is written
// before the stop, and goes once the new server is the serving one, or the old one runs again with the installation's files.
func stoppedPath(dir string) string { return filepath.Join(dir, "server", "stopped") }

// replace is an upgrade without room for two servers: the serving one stops and stays on the machine until the new one was watched.
// When anything fails it is started again as it was; only pre-deployment migrations ran, which it runs beside.
func (s *serverRuntime) replace(ctx context.Context, next string, hold time.Duration, sameImage bool, progress func(string)) error {
	name := slotContainer(s.owner, next)
	progress("stopping the serving server for a moment; there is no room for two")
	if err := WritePrivateFile(stoppedPath(s.dir), []byte(s.slot+"\n")); err != nil {
		return err
	}
	stop, cancel := context.WithTimeout(ctx, (serverStopSeconds+15)*time.Second)
	_, err := dockerWithDeadline(stop, "stop", "--time", strconv.Itoa(serverStopSeconds), slotContainer(s.owner, s.slot))
	cancel()
	if err == nil {
		err = s.startServer(ctx, next)
	}
	var base uint64
	if err == nil {
		base, err = serverErrors(ctx, s.address(next))
	}
	if err == nil {
		err = s.route(ctx, serverRoute{Serving: s.address(next)}, true)
	}
	if err == nil {
		progress("every request on the new server" + holding(hold))
		err = s.hold(ctx, next, hold, base, false)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("the new server did not work: %w; the previous one was started again", err), s.rollBack(name))
	}
	return s.promote(ctx, next, sameImage, progress)
}

// takeBack ends an upgrade that died while the serving server was stopped (replace): that server runs again, whatever the files of the
// installation say by now, and no migration runs. kept is true when it stays like that until an update is asked for again.
func (s *serverRuntime) takeBack(ctx context.Context) (kept bool, err error) {
	data, err := readPrivateFile(stoppedPath(s.dir), 16)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	name := slotContainer(s.owner, s.slot)
	_, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return false, err
	}
	if !exists || strings.TrimSpace(string(data)) != s.slot { // the new server had taken over, or somebody removed the old one
		return false, os.Remove(stoppedPath(s.dir))
	}
	if err := s.rollBack(slotContainer(s.owner, otherSlot(s.slot))); err != nil {
		return false, err
	}
	fmt.Fprintln(s.out, "The upgrade stopped halfway; the previous server serves again.")
	if fileExists(upgradeRequestPath(s.dir)) || s.servingSpec(ctx) == s.spec(LiveServerInputs(s.dir)) {
		return false, os.Remove(stoppedPath(s.dir))
	}
	s.status("failed", s.c.Images.Server, "the upgrade stopped halfway; the previous server serves again. Run the update again")
	return true, nil
}

// promote makes next the serving slot, retires the old server, and only then runs the post-deployment migrations. An old server of the
// same image can run beside those, so it ends its connections in the background.
func (s *serverRuntime) promote(ctx context.Context, next string, sameImage bool, progress func(string)) error {
	old := s.slot
	if err := WritePrivateFile(slotPath(s.dir), []byte(next+"\n")); err != nil {
		return errors.Join(err, s.rollBack(slotContainer(s.owner, next)))
	}
	s.slot = next
	if err := os.Remove(stoppedPath(s.dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	oldName := slotContainer(s.owner, old)
	// The retired server stops its background workers and hands their leadership over (SIGUSR1).
	if running, _ := containerRunning(ctx, oldName, s.owner); running { // replace stopped it already
		if _, err := docker(ctx, "kill", "--signal=SIGUSR1", oldName); err != nil {
			fmt.Fprintln(s.out, "Warning: the previous server was not told to hand over its workers; it stops after draining.")
		}
	}
	retire := func() error {
		waitDrained(ctx, s.address(old), ServerDrainTimeout)
		return stopOwned(ctx, oldName, s.owner, serverStopSeconds)
	}
	if sameImage {
		s.retiring.Go(func() {
			defer safego.Report()
			if err := retire(); err != nil && ctx.Err() == nil { // a stop of the service leaves it to the next one (adopt)
				fmt.Fprintln(s.out, "Warning: the previous server did not stop; run pbh restart:", err)
			}
		})
	} else {
		progress("everybody is on the new server; waiting for the last open connections of the previous one, until " + time.Now().Add(ServerDrainTimeout).Format("15:04") + " at the latest")
		if err := retire(); err != nil {
			// Never a post-deployment migration while an older server may still run: the next service start retries.
			s.status("migrate_failed", s.c.Images.Server, "the previous server did not stop, so the post-deployment migrations wait: "+err.Error()+"; run pbh restart")
			return nil
		}
	}
	progress("post-deployment migrations")
	if err := s.migrate(ctx, false); err != nil {
		detail, exit := err.Error(), (*ChildExit)(nil)
		if errors.As(err, &exit) && exit.LastLine != "" {
			detail += ": " + exit.LastLine
		}
		s.status("migrate_failed", s.c.Images.Server, detail)
		return nil
	}
	fmt.Fprintln(s.out, "Upgrade done: the new server serves every request.")
	s.status("ready", s.c.Images.Server, "")
	return nil
}

// rollBack sends every request to the serving server, started again when it was stopped, and stops the new one. It runs on its own
// deadline: a stop of the service must still put the routes back.
func (s *serverRuntime) rollBack(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), serverReadyTimeout+2*time.Minute)
	defer cancel()
	serving := slotContainer(s.owner, s.slot)
	running, err := containerRunning(ctx, serving, s.owner)
	if err != nil {
		return err
	}
	var errs []error
	if !running {
		errs = append(errs, stopOwned(ctx, name, s.owner, serverStopSeconds)) // first: there may be no room for two
		if _, err := docker(ctx, "start", serving); err != nil {
			errs = append(errs, errors.New("the previous server could not be started again"))
		} else {
			errs = append(errs, waitServerReady(ctx, s.address(s.slot), serving, s.owner, serverReadyTimeout))
		}
	}
	errs = append(errs, s.route(ctx, serverRoute{Serving: s.address(s.slot)}, true), stopOwned(ctx, name, s.owner, serverStopSeconds))
	return errors.Join(errs...)
}

// aborted is red once pbh update --abort asked the running upgrade to stop.
func (s *serverRuntime) aborted() error {
	if fileExists(upgradeAbortPath(s.dir)) {
		return errors.New("stopped by pbh update --abort")
	}
	return nil
}

// hold is one traffic step's gate, deploy/release.py's hold (every check round green, and the server 5xx count since
// the step began 0, release.py:142-160): for d, every upgradeTick, the new server must run and answer /readyz, the
// serving one must run, and the new server's 5xx count must still be base, its count when it started. An abort
// request or a stop of the service ends it red. beside is false when the serving server was stopped to make room (replace).
func (s *serverRuntime) hold(ctx context.Context, slot string, d time.Duration, base uint64, beside bool) error {
	deadline := time.Now().Add(d)
	for {
		if err := s.aborted(); err != nil {
			return err
		}
		if err := s.running(ctx, slotContainer(s.owner, slot), "new server"); err != nil {
			return err
		}
		if beside {
			if err := s.running(ctx, slotContainer(s.owner, s.slot), "serving server"); err != nil {
				return err
			}
		}
		if err := serverAnswers(ctx, s.address(slot), "/readyz"); err != nil {
			return fmt.Errorf("the new server is not ready (%w)", err)
		}
		errorsNow, err := serverErrors(ctx, s.address(slot))
		if err != nil {
			return fmt.Errorf("read the new server's request counts: %w", err)
		}
		if errorsNow < base {
			return errors.New("the new server restarted")
		}
		if errorsNow > base {
			return fmt.Errorf("the new server answered %d requests with a 5xx error", errorsNow-base)
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(upgradeTick):
		}
	}
}

// serverErrors is the number of requests the server at address answered with a 5xx since it started: the server's
// paperboat_server_http_requests_total{status_class="5xx"} (server/internal/telemetry/metrics.go), read from its
// loopback-only /metrics.
func serverErrors(ctx context.Context, address string) (uint64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL(address, "/metrics"), nil)
	if err != nil {
		return 0, err
	}
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	var body struct {
		Data struct {
			Typed *[]struct {
				Name   string `json:"name"`
				Labels []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"labels"`
				Value uint64 `json:"value"`
			} `json:"typed"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&body); err != nil {
		return 0, errors.New("the metrics are not the server's JSON")
	}
	if body.Data.Typed == nil {
		return 0, errors.New("the metrics have no request counts")
	}
	var total uint64
	for _, sample := range *body.Data.Typed {
		if sample.Name != "paperboat_server_http_requests_total" {
			continue
		}
		for _, label := range sample.Labels {
			if label.Name == "status_class" && label.Value == "5xx" {
				total += sample.Value
			}
		}
	}
	return total, nil
}

// openConnections counts the established TCP connections to address's port on this host (the server and the proxy
// share the host network); a variable so tests can fake it.
var openConnections = func(address string) (int, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return 0, err
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(table)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return 0, err
		}
		count += establishedOnPort(data, number)
	}
	return count, nil
}

// establishedOnPort counts the ESTABLISHED (state 01) rows of a /proc/net/tcp table whose local port is port.
func establishedOnPort(table []byte, port int) int {
	count := 0
	scanner := bufio.NewScanner(bytes.NewReader(table))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 || fields[3] != "01" {
			continue
		}
		_, hexPort, ok := strings.Cut(fields[1], ":")
		if local, err := strconv.ParseUint(hexPort, 16, 16); ok && err == nil && int(local) == port {
			count++
		}
	}
	return count
}

// waitDrained waits until no connection to the old server is open, or timeout.
func waitDrained(ctx context.Context, address string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n, err := openConnections(address); err == nil && n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// ServerCheckTimeout bounds one CheckServer (a configuration check and two schema reads).
const ServerCheckTimeout = 2 * time.Minute

// ServerSchema is `paperboat-server schema`'s answer: the database's newest applied migration, the image's newest
// embedded one, and the image's post-deployment migrations.
type ServerSchema struct {
	Database   int64   `json:"database"`
	Image      int64   `json:"image"`
	PostDeploy []int64 `json:"post_deploy"`
}

// CheckServer runs `paperboat-server schema` of c's server image with the inputs in: the whole configuration check the
// version makes when it starts, and what it knows of the schema. It changes nothing.
func CheckServer(ctx context.Context, dir string, c ServerConfig, in ServerInputs) (ServerSchema, error) {
	var schema ServerSchema
	if err := os.MkdirAll(serverDataDir(dir), 0o700); err != nil { // mounted; a first install has none yet
		return schema, err
	}
	check, cancel := context.WithTimeout(ctx, ServerCheckTimeout)
	defer cancel()
	owner := installationOwner(dir)
	cmd := exec.CommandContext(check, "docker", serverArgs(dir, c, owner, false, serverRun{command: []string{"schema"}, in: in})...)
	var stdout bytes.Buffer
	tail := &lineTail{}
	cmd.Stdout, cmd.Stderr = &stdout, tail
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		cleanup, stop := context.WithTimeout(context.Background(), commandTimeout) // a killed client leaves its container
		defer stop()
		_, _ = docker(cleanup, "rm", "--force", serverContainer(owner, "schema"))
		return schema, &ChildExit{Err: err, LastLine: tail.explainingLine()}
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &schema); err != nil || schema.Image <= 0 {
		return schema, errors.New("the server image did not report its schema (paperboat-server schema)")
	}
	return schema, nil
}

// ServerSettingNames are the settings a server image reads (`paperboat-server settings`).
type ServerSettingNames struct {
	Plain   []string `json:"plain"`
	Secrets []string `json:"secrets"` // each as NAME or NAME_FILE
}

// AskServerSettings asks the server image, which must be on this machine, for the names it reads. The container gets no
// setting, no secret, no file and no network.
func AskServerSettings(ctx context.Context, image string) (ServerSettingNames, error) {
	var names ServerSettingNames
	out, err := docker(ctx, "run", "--rm", "--pull", "never", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", image, "/usr/local/bin/paperboat-server", "settings")
	if err != nil {
		return names, fmt.Errorf("ask the server image for its settings: %w", err)
	}
	if err := json.Unmarshal(out, &names); err != nil || len(names.Plain) == 0 || len(names.Secrets) == 0 {
		return names, errors.New("the server image did not report its settings (paperboat-server settings)")
	}
	return names, nil
}

// StageServerInputs writes a candidate's inputs beside the installation, owner-only, for CheckServer and ServerSpec
// before install writes them: secrets (nil: the installation's own) and the settings env (nil: none).
func StageServerInputs(dir string, secrets map[string]string, env []byte) (ServerInputs, func(), error) {
	if err := os.MkdirAll(filepath.Join(dir, "server"), 0o700); err != nil {
		return ServerInputs{}, nil, err
	}
	stage, err := os.MkdirTemp(filepath.Join(dir, "server"), "stage-")
	if err != nil {
		return ServerInputs{}, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(stage) }
	in := ServerInputs{Secrets: filepath.Join(stage, "secrets")}
	write := func(path string, data []byte) {
		if err == nil {
			err = WritePrivateFile(path, data)
		}
	}
	if err = os.Mkdir(in.Secrets, 0o700); err != nil {
		cleanup()
		return in, nil, err
	}
	entries, readErr := os.ReadDir(ServerSecretsDir(dir))
	if secrets != nil {
		entries = nil // a new settings file names every secret
	}
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		cleanup()
		return in, nil, readErr
	}
	for _, entry := range entries {
		data, readErr := readPrivateFile(filepath.Join(ServerSecretsDir(dir), entry.Name()), MaxServerSecretBytes)
		if readErr != nil {
			cleanup()
			return in, nil, readErr
		}
		write(filepath.Join(in.Secrets, entry.Name()), data)
	}
	for name, value := range secrets {
		write(filepath.Join(in.Secrets, name), []byte(strings.TrimSpace(value)+"\n"))
	}
	if env != nil {
		in.EnvFile = filepath.Join(stage, "env")
		write(in.EnvFile, env)
	}
	if err != nil {
		cleanup()
		return in, nil, err
	}
	return in, cleanup, nil
}

// ServerSpec is the spec label a server started with c and the inputs in carries; ServingServerSpec is the serving
// server's ("" when none runs). Install compares them to tell whether its run rolls a new server out.
func ServerSpec(ctx context.Context, dir string, c ServerConfig, in ServerInputs) string {
	s := &serverRuntime{dir: dir, c: c, owner: installationOwner(dir), journald: journaldAvailable(ctx)}
	return s.spec(in)
}

// ServingServerSpec returns the serving server's spec label, "" when it does not run.
func ServingServerSpec(ctx context.Context, dir string) string {
	info, exists, err := inspectContainer(ctx, slotContainer(installationOwner(dir), ServingSlot(dir)))
	if err != nil || !exists || !info.Running {
		return ""
	}
	return info.Spec
}
