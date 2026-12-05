//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
)

func runBootstrap(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("server", "", "Paperboat server URL")
	legacyToken := flags.String("enrollment-token", "", "dashboard enrollment token (deprecated; use --enrollment-token-file)")
	tokenFile := flags.String("enrollment-token-file", "", "absolute owner-only dashboard enrollment token file")
	name := flags.String("name", "", "User machine name")
	shell := flags.String("shell", "", "Absolute login shell (default: auto-detect)")
	stateRoot := flags.String("state-root", "", "Paperboat runtime state directory")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New("bootstrap accepts flags only")
	}

	if *legacyToken != "" && *tokenFile != "" {
		return errors.New("use only one enrollment token source")
	}
	token := strings.TrimSpace(*legacyToken)
	var tokenFileErr error
	if *tokenFile != "" {
		token, tokenFileErr = bootstrap.ReadEnrollmentTokenFile(*tokenFile)
		if tokenFileErr != nil {
			// The first process removes the token after the server accepts the
			// pairing. Check the protected resume journal before rejecting a
			// missing file so a later process can continue by verifier.
			token = ""
		}
	}
	aliasExplicit := strings.TrimSpace(*name) != ""
	if !aliasExplicit {
		// Dashboard one-shot commands intentionally contain only the opaque
		// enrollment token. Use the operating-system hostname when no explicit
		// name was supplied so a non-interactive curl|bash command never blocks
		// or fails on an empty stdin stream.
		if detected, detectErr := os.Hostname(); detectErr == nil {
			detected = strings.TrimSpace(detected)
			// macOS commonly reports a fully-qualified local hostname (for
			// example, macmini.lan), while machine names are single DNS labels.
			// Keep the stable first label as the machine alias.
			if dot := strings.IndexByte(detected, '.'); dot > 0 {
				detected = detected[:dot]
			}
			*name = detected
		}
	}
	*name = strings.TrimSpace(*name)
	if err := machinename.Validate(strings.TrimSpace(*name)); err != nil {
		return fmt.Errorf("invalid machine name: %w", err)
	}
	account, err := currentUnixUser()
	if err != nil || account.Username == "" {
		return errors.New("could not resolve enrolled user")
	}
	group, err := user.LookupGroupId(account.Gid)
	if err != nil || group.Name == "" {
		return errors.New("could not resolve enrolled group")
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid < 0 {
		return errors.New("could not resolve enrolled uid")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid < 0 {
		return errors.New("could not resolve enrolled gid")
	}
	// Root is a supported enrollment account. Dashboard-issued one-shot
	// commands are intentionally non-interactive, so do not require a
	// confirmation prompt that would fail when stdin is piped from curl.
	resolvedShell, err := resolveUserShell(ctx, *shell, os.Getenv)
	if err != nil {
		return err
	}
	workspace, err := canonicalUserHome()
	if err != nil {
		return err
	}
	if *stateRoot == "" {
		root, err := helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			return err
		}
		*stateRoot = root
	}
	identityStore, err := identity.Open(identity.Config{StateRoot: *stateRoot})
	if err != nil {
		return err
	}
	publicIdentityKey := base64.RawURLEncoding.EncodeToString(identityStore.Current().Public())
	pairingSSHUser, pairingSSHPort := unixBootstrapSSHFields(account.Username)
	resume, resumeErr := bootstrap.LoadResume(*stateRoot, *serverURL, publicIdentityKey, token, *name, serverclock.Now().UTC())
	if err := rejectFreshBootstrapOverEnrollment(identityStore, resumeErr); err != nil {
		return err
	}
	authenticatedResume := resume.AuthenticatedSetup && (resumeErr == nil || runtimeCausesOnly(resumeErr, bootstrap.ErrResumeExpired) && resume.PairingStarted)
	if resume.AuthenticatedSetup && !authenticatedResume {
		return bootstrap.ErrResumeExpired
	}
	if resume.RuntimeEnrolled && !resume.RuntimeReady && (resumeErr == nil || runtimeCausesOnly(resumeErr, bootstrap.ErrResumeExpired)) {
		if err := validateBootstrapRecovery(ctx, identityStore, resume); err != nil {
			return err
		}
	}
	var material bootstrap.Material
	if resume.RuntimeReady && (resumeErr == nil || runtimeCausesOnly(resumeErr, bootstrap.ErrResumeExpired)) {
		if err := validateBootstrapFinalization(identityStore, resume); err != nil {
			return err
		}
		material = *resume.Material
		fmt.Fprintln(stderr, "Finishing the existing machine enrollment") // the next live step follows at once
	} else if authenticatedResume {
		config := bootstrap.Config{ServerURL: *serverURL, Alias: *name, WorkspaceRoot: workspace, Verifier: resume.Verifier, PublicIdentityKey: publicIdentityKey, RuntimeVersions: map[string]string{"pb": buildinfo.Version}, SSHUser: pairingSSHUser, SSHPort: pairingSSHPort}
		recovering := newPairStep(stderr, "Completing authenticated machine setup...")
		recovering.spin()
		material, err = bootstrap.RecoverMaterial(ctx, config, resume.RuntimeEnrolled)
		recovering.end(err == nil)
		if err == nil {
			err = bootstrap.ValidateAuthenticatedSetupMaterial(resume, material)
		}
		if err != nil {
			return err
		}
		resume.PairingStarted = true
		resume.Material = &material
		if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
			return fmt.Errorf("persist authenticated machine setup material: %w", err)
		}
	} else {
		material, resume, err = resumeOneShotEnrollment(ctx, oneShotResumeInput{
			StateRoot: *stateRoot, TokenFile: *tokenFile, TokenFileErr: tokenFileErr,
			Config: bootstrap.Config{ServerURL: *serverURL, EnrollmentToken: token, Alias: *name, AliasExplicit: aliasExplicit, WorkspaceRoot: workspace, PublicIdentityKey: publicIdentityKey, RuntimeVersions: map[string]string{"pb": buildinfo.Version}, SSHUser: pairingSSHUser, SSHPort: pairingSSHPort, ReplacesMachineID: bootstrap.LoadReplacement(time.Now())},
			Resume: resume, ResumeErr: resumeErr, Status: stderr,
		}, defaultOneShotResumeOperations())
		if err != nil {
			return err
		}
	}
	// Each enrollment initializes its CLI profile and durable runtime.
	if err := completeBootstrapCLIResume(ctx, *stateRoot, *serverURL, material, &resume, installBootstrapCLI, bootstrap.SaveResume); err != nil {
		if shouldInstallBootstrapCLI(material) {
			return fmt.Errorf("initialize Paperboat CLI session: %w", err)
		}
		return err
	}
	sshUser, sshPort := unixBootstrapSSHFields(account.Username)
	if err := saveBootstrapRegistration(identityStore, *serverURL, material, sshUser, sshPort); err != nil {
		return fmt.Errorf("save machine registration: %w", err)
	}
	if !shouldInstallBootstrapRuntime(material) {
		return errors.New("enrollment does not contain a managed runtime identity")
	}
	fmt.Fprintln(stderr, "Enrollment accepted.")
	// A live step through the listener and runtime download (minutes on a slow link).
	settingUp := newPairStep(stderr, "Setting up the machine service...")
	settingUp.spin()
	defer settingUp.end(false) // every early return stops this step's output
	client, err := enrollment.NewClient(nil, 15*time.Second)
	if err != nil {
		return failBootstrapBeforeRuntime(ctx, err, material, *stateRoot, "artifact_verification")
	}
	wasRuntimeEnrolled := resume.RuntimeEnrolled
	if err := prepareInstalledBootstrapListener(ctx, *stateRoot, &material, &resume, "u"+strconv.Itoa(uid), strconv.Itoa(uid)); err != nil {
		return err
	}
	if resume.RuntimeReady {
		// The journal preserves its original binding, but expired one-shot
		// credentials must never be used to create a replacement runtime.
		material.ReuseIdentity = true
		material.EnrollmentCredential = ""
	}
	artifactPath, err := prepareUnixBootstrapRuntime(ctx, &material, *stateRoot, client, resume.RuntimeEnrolled, func() error {
		resume.RuntimeEnrolled = true
		return bootstrap.SaveResume(*stateRoot, resume)
	})
	if err != nil {
		var checkpointErr *runtimeEnrollmentCheckpointError
		if errors.As(err, &checkpointErr) {
			return err
		}
		if !material.ReuseIdentity {
			return failBootstrapBeforeRuntime(ctx, err, material, *stateRoot, "artifact_verification")
		}
		return failBootstrapInstallation(ctx, err, material, *stateRoot, "artifact_verification")
	}
	{
		controlSource, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: material.ControlURL, StateRoot: *stateRoot, Timeout: 15 * time.Second})
		if err != nil {
			return fmt.Errorf("initialize machine control credential source: %w", err)
		}
		if _, err := controlSource.EnsureInitial(ctx); err != nil {
			return fmt.Errorf("persist machine control credential: %w", err)
		}
	}
	settingUp.end(true)

	if NoSystemd() {
		// A container pairs and stops here: hostd runs in the foreground, so no service is installed.
		if err := bootstrap.ClearResume(*stateRoot); err != nil {
			return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
		}
		// Paperboat runs as this user's own daemon (root included), started detached from its unit file because
		// there is no systemd to start it.
		return startUserDaemonWithoutSystemd(ctx, stderr)
	}
	source, err := installsource.Inspect(artifactPath, buildinfo.Version, buildinfo.Distribution)
	if err != nil {
		return err
	}
	executable := artifactPath
	home, err := os.UserHomeDir()
	if err != nil {
		return failBootstrapInstallation(ctx, err, material, *stateRoot, "service_install")
	}
	commandDirectory := filepath.Join(home, ".local", "bin")
	servicePath := os.Getenv("PATH")
	if !pathListContains(servicePath, commandDirectory) {
		servicePath = commandDirectory + string(os.PathListSeparator) + servicePath
	}
	installRequest := hostinstall.Request{
		Schema: hostinstall.SchemaV1, Platform: runtime.GOOS, User: account.Username, UID: uid, Group: group.Name, GID: gid,
		Executable: executable, Artifact: hostinstall.InstallationTarget(source), Source: source,
		Home: home, Path: servicePath, StateRoot: *stateRoot, WorkspaceRoot: workspace, ControlURL: material.ControlURL,
		UserMachineID: material.UserMachineID, Shell: resolvedShell, HelperListenAddress: material.HelperListenAddress,
		InstallationGeneration: material.InstallationGeneration,
	}
	previousGeneration, generationErr := readWorkerGeneration(*stateRoot)
	if generationErr != nil && !runtimeCausesOnly(generationErr, os.ErrNotExist) {
		return &installationStageError{Stage: "service_readiness", Cause: generationErr}
	}
	if previousGeneration == ^uint64(0) {
		return &installationStageError{Stage: "service_readiness", Cause: runtimeFailure("runtime generation cannot advance")}
	}
	minimumGeneration := previousGeneration + 1
	resumingWorker := wasRuntimeEnrolled && previousGeneration > 0
	if resumingWorker {
		minimumGeneration = previousGeneration
	}
	readinessStarted := time.Now().UTC()
	fmt.Fprintln(stderr, "Paperboat must run before login and while this account is logged out.")
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "Administrator approval is required to install its durable system service.")
	}
	// Administrator approval is interactive and has no product deadline; only
	// the installation that follows is bounded.
	if err := approveAdministrator(ctx, stdin, stderr); err != nil {
		return &installationStageError{Stage: "service_install", Cause: err, Undo: executable}
	}
	starting := newPairStep(stderr, "Starting the machine services...")
	defer starting.end(false)
	installCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	// Any sudo password is asked first on a clean line; the step then spins through the install.
	if authorizeSudoForStep(installCtx) {
		starting.spin()
	} else {
		starting.plain()
	}
	if err := authorizeServiceInstall(installCtx, executable, installRequest, stdin, starting.stopOnWrite(stdout), starting.stopOnWrite(stderr)); err != nil {
		// Missing or delayed administrator approval is locally retryable. The
		// protected journal and runtime identity must survive so the next run
		// does not need the already-consumed one-shot token. The pb running now is the only one installed yet.
		return &installationStageError{Stage: "service_install", Cause: err, Undo: executable}
	}
	workerCommand, err := installWorkerCommand(commandDirectory, systemWorkerExecutable())
	if err != nil {
		if resumingWorker {
			return &installationStageError{Stage: "service_install", Cause: err}
		}
		starting.end(false)
		failureErr := errors.Join(err, rollbackFirstInstall(ctx, executable, nil, stdin, stdout, stderr))
		return failBootstrapInstallation(ctx, failureErr, material, *stateRoot, "service_install")
	}
	// The services are installed; the readiness wait below can take up to 90 s, so it gets its own live step
	// instead of a silent pause after the approval prompt (the installer looked frozen here).
	starting.end(true)
	starting = newPairStep(stderr, "Waiting for the machine services to become ready...")
	starting.spin()
	defer starting.end(false) // every early return stops this step's output
	readyCtx, readyCancel := context.WithTimeout(ctx, 90*time.Second)
	defer readyCancel()
	healthClient := &http.Client{Timeout: 2 * time.Second}
	var firstReadinessErr, lastReadinessErr error
	failedProbes := 0
	lastPending := probeHelperHealth
	for {
		request, requestErr := http.NewRequestWithContext(readyCtx, http.MethodGet, "http://"+material.HelperListenAddress+"/healthz", nil)
		var response *http.Response
		if requestErr == nil {
			response, requestErr = healthClient.Do(request)
		}
		ready, pending, probeErr := checkBootstrapWorkerReadyNamed(readyCtx, response, *stateRoot, source.Version, minimumGeneration, readinessStarted, true)
		updaterReady, updaterErr := checkBootstrapUpdaterReady(readyCtx, source.Version, uid)
		if requestErr != nil {
			pending = probeHelperHealth
		} else if pending == "" && !updaterReady {
			pending = probeUpdaterSocket
		}
		if pending != "" {
			lastPending = pending
		}
		lastReadinessErr = runtimeFailureIfAny("runtime readiness is not confirmed", requestErr, probeErr, updaterErr)
		if lastReadinessErr != nil {
			if failedProbes++; failedProbes == 1 {
				firstReadinessErr = lastReadinessErr
			}
		}
		if requestErr == nil && ready && updaterReady {
			resume.RuntimeReady = true
			if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
				return &installationStageError{Stage: "service_readiness", Cause: fmt.Errorf("checkpoint existing runtime finalization: %w", err)}
			}
			starting.end(true)
			// The commit runs the privileged helper again and can take over 10 s (13.9 s silent on a G-33 Mac),
			// so it is its own live step.
			finishing := newPairStep(stderr, "Finishing the machine service installation...")
			finishing.spin()
			if err := authorizeServiceOperation(ctx, executable, "commit", installRequest, finishing.stopOnWrite(stdout), finishing.stopOnWrite(stderr)); err != nil {
				finishing.end(false)
				return &installationStageError{Stage: "service_readiness", Cause: runtimeFailure("installation commit could not be confirmed; keep the installed files and run pb doctor before retrying", err)}
			}
			if err := workerCommand.Commit(); err != nil {
				finishing.end(false)
				return &installationStageError{Stage: "service_install", Cause: fmt.Errorf("remove previous pb command backup: %w", err)}
			}
			finishing.end(true)
			// Runtime startup and commit may consume their readiness budget.
			// Canonical daemon cutover gets its own bounded readiness window.
			connecting := newPairStep(stderr, "Connecting to Paperboat...")
			connecting.spin()
			daemonCtx, daemonCancel := context.WithTimeout(ctx, daemonBindWindow)
			err := bindBootstrapDaemon(daemonCtx, material.ControlURL, source.Version)
			daemonCancel()
			connecting.end(err == nil)
			if err != nil {
				return &installationStageError{Stage: "daemon_readiness", Cause: err}
			}
			paired := pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate)
			paired = namedReadyMessage(paired, material.Alias)
			environment := newPairStep(stderr, "Setting up encrypted environment...")
			environment.spin()
			environmentErr := hostruntime.PreparePairEnvironment(ctx, *stateRoot, material.ControlURL, httptransport.Default())
			environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
			if err := bootstrap.ClearResume(*stateRoot); err != nil {
				return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
			}
			return reportPairEnvironment(stdout, environmentErr, paired)
		}
		select {
		case <-readyCtx.Done():
			if resumingWorker {
				return &installationStageError{Stage: "service_readiness", Cause: &readinessProbeError{Probe: lastPending, Err: runtimeFailure("existing installation retained; retry enrollment after restoring runtime readiness", runtimeContextFailure(readyCtx), readinessFailures(firstReadinessErr, lastReadinessErr, failedProbes))}}
			}
			starting.end(false)
			failureErr := errors.Join(&readinessProbeError{Probe: lastPending, Err: runtimeFailure("host service did not become ready", runtimeContextFailure(readyCtx), readinessFailures(firstReadinessErr, lastReadinessErr, failedProbes))}, rollbackFirstInstall(ctx, executable, workerCommand, stdin, stdout, stderr))
			return failBootstrapInstallation(ctx, failureErr, material, *stateRoot, "service_readiness")
		case <-time.After(time.Second):
		}
	}
}

// bootstrapUpdaterReady verifies that the newly installed managed updater is
// actually serving its authenticated control socket before enrollment is
// reported complete. A machine runtime must not return with pb update/check
// pointing at a service that has not started yet.

func checkBootstrapUpdaterReady(ctx context.Context, expectedVersion string, uid int) (bool, error) {
	layout, err := service.UserLayout(runtime.GOOS, uid)
	if err != nil {
		return false, err
	}
	client, err := updated.NewClient(layout.UpdaterSocket, 2*time.Second)
	if err != nil {
		return false, err
	}
	response, err := client.Status(ctx)
	return err == nil && response.Status == "ok" && response.Version == expectedVersion, err
}
func checkBootstrapWorkerReady(ctx context.Context, response *http.Response, stateRoot, version string, minimum uint64, since time.Time, requireService bool) (ready bool, resultErr error) {
	ready, _, resultErr = checkBootstrapWorkerReadyNamed(ctx, response, stateRoot, version, minimum, since, requireService)
	return ready, resultErr
}

// checkBootstrapWorkerReadyNamed also returns the first readiness probe that is not yet satisfied, so a timed-out
// pairing can say which one never came up (the 2026.12.01.1 macOS failure printed only "confirming system service
// readiness" and nobody could tell which probe waited).
func checkBootstrapWorkerReadyNamed(ctx context.Context, response *http.Response, stateRoot, version string, minimum uint64, since time.Time, requireService bool) (ready bool, pending string, resultErr error) {
	if response == nil || response.Body == nil {
		return false, probeHelperHealth, nil
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			ready = false
			resultErr = withCleanup("closing runtime readiness response failed", resultErr, err)
		}
	}()
	matches, err := checkBootstrapHealthMatches(response, version)
	if err != nil || !matches {
		return false, probeHelperHealth, err
	}
	generation, err := readWorkerGeneration(stateRoot)
	if err != nil || generation == 0 || generation < minimum {
		return false, probeWorkerGeneration, err
	}
	heartbeat, err := checkServerHeartbeatReady(stateRoot, version, generation, since)
	if err != nil || !heartbeat {
		return false, probeServerHeartbeat, err
	}
	if requireService {
		_, err := systemServiceScope(ctx)
		if err != nil {
			return false, probeSystemServiceScope, err
		}
	}
	return true, "", nil
}

func checkServerHeartbeatReady(stateRoot, expectedVersion string, generation uint64, acceptedAfter time.Time) (bool, error) {
	var receipt struct {
		Schema           string    `json:"schema"`
		WorkerGeneration uint64    `json:"worker_generation"`
		ReporterVersion  string    `json:"reporter_version"`
		AcceptedAt       time.Time `json:"accepted_at"`
	}
	if err := decodeStrictFile(filepath.Join(stateRoot, "runtime", "server-heartbeat.json"), 4096, &receipt); err != nil {
		return false, err
	}
	return receipt.Schema == "paperboat.server-heartbeat/v1" && generation > 0 && receipt.WorkerGeneration == generation && receipt.ReporterVersion == expectedVersion && !receipt.AcceptedAt.IsZero() && !receipt.AcceptedAt.Before(acceptedAfter), nil
}

func checkBootstrapHealthMatches(response *http.Response, expectedVersion string) (bool, error) {
	if response == nil || response.Body == nil {
		return false, nil
	}
	if response.StatusCode != http.StatusOK {
		return false, runtimeHTTPFailure{status: response.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10+1))
	if err != nil {
		return false, runtimeFailure("reading runtime readiness response failed", err)
	}
	if len(body) == 0 || len(body) > 64<<10 {
		return false, runtimeFailure("runtime readiness response has an invalid size")
	}
	// /healthz is intentionally a stable liveness endpoint. Older managed
	// hostd releases returned the full health snapshot, while the current
	// endpoint returns only {"live":true}. The signed artifact version is
	// proven independently by worker-boot and server-heartbeat below, so do
	// not require mutable diagnostics fields from the liveness response.
	var liveness struct {
		Live bool `json:"live"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	var extra any
	if err := decoder.Decode(&liveness); err != nil {
		return false, runtimeFailure("runtime readiness response is invalid", err)
	}
	if err := decoder.Decode(&extra); err != io.EOF {
		return false, runtimeFailure("runtime readiness response contains trailing data", err)
	}
	if !liveness.Live {
		return false, nil
	}
	var snapshot health.Snapshot
	if json.Unmarshal(body, &snapshot) == nil && snapshot.Version != "" && snapshot.Version != expectedVersion {
		return false, nil
	}
	return true, nil
}

func readWorkerGeneration(stateRoot string) (uint64, error) {
	var state struct {
		Schema     string    `json:"schema"`
		OSBootID   string    `json:"os_boot_id"`
		Generation uint64    `json:"generation"`
		StartedAt  time.Time `json:"started_at"`
	}
	if err := decodeStrictFile(filepath.Join(stateRoot, "runtime", "worker-boot.json"), 4096, &state); err != nil {
		return 0, err
	}
	if state.Schema != "paperboat.worker-boot/v1" || state.OSBootID == "" || state.Generation < 1 || state.StartedAt.IsZero() {
		return 0, runtimeFailure("runtime worker generation receipt is invalid")
	}
	return state.Generation, nil
}

func failBootstrapInstallation(ctx context.Context, cause error, material bootstrap.Material, stateRoot, stage string) error {
	reportErr := reportInstallationFailure(ctx, material, stateRoot, stage)
	var cleanupErr error
	if !material.ReuseIdentity && reportErr == nil {
		cleanupErr = removeNewEnrollmentCredentials(stateRoot)
	}
	var clearErr error
	if reportErr == nil {
		// The server has moved this enrollment to retryable failure and will
		// require a new dashboard token. Remove the old verifier binding so
		// that replacement enrollment is not rejected as a token mismatch.
		clearErr = bootstrap.ClearResume(stateRoot)
	}
	return spentEnrollmentError(stage, material, reportErr, cleanupErr, errors.Join(cause, reportErr, cleanupErr, clearErr))
}

func failBootstrapBeforeRuntime(ctx context.Context, cause error, material bootstrap.Material, stateRoot, stage string) error {
	reportErr := reportInstallationFailureWithEnrollmentCredential(ctx, material, stage)
	var cleanupErr, clearErr error
	if reportErr == nil {
		if !material.ReuseIdentity {
			cleanupErr = removeNewEnrollmentCredentials(stateRoot)
		}
		clearErr = bootstrap.ClearResume(stateRoot)
	}
	return spentEnrollmentError(stage, material, reportErr, cleanupErr, errors.Join(cause, reportErr, cleanupErr, clearErr))
}

// spentEnrollmentError says to get a new enrollment only when a fresh pair will really be accepted: the server
// took the failure report and this first pairing's registration is gone.
func spentEnrollmentError(stage string, material bootstrap.Material, reportErr, cleanupErr, cause error) error {
	spent := reportErr == nil && cleanupErr == nil && !material.ReuseIdentity
	return &installationStageError{Stage: stage, Cause: cause, TokenSpent: spent}
}

func removeNewEnrollmentCredentials(stateRoot string) error {
	if !filepath.IsAbs(stateRoot) {
		return bootstrap.ErrInvalid
	}
	info, err := os.Lstat(stateRoot)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return bootstrap.ErrInvalid
	}
	var result error
	// The registration would refuse the next fresh pair as "already enrolled"; the machine key itself is kept.
	for _, name := range []string{"runtime-identity.json", "machine-registration.json", "machine-control.json", "peer-endpoint.json"} {
		path := filepath.Join(stateRoot, name)
		info, err := os.Lstat(path)
		if runtimeCausesOnly(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
			result = errors.Join(result, bootstrap.ErrInvalid)
			continue
		}
		result = errors.Join(result, os.Remove(path))
	}
	return result
}

var sudoExecutable = "/usr/bin/sudo"

// approveAdministrator obtains sudo credentials before any bounded privileged
// step, so a slow password entry cannot consume an installation deadline.
func approveAdministrator(ctx context.Context, stdin io.Reader, stderr io.Writer) error {
	if runningAsRoot() {
		return nil
	}
	// A passwordless grant needs no approval. `sudo -v` still asks for a password
	// when another matching sudoers entry has none (a stock `(ALL:ALL) ALL` rule
	// beside a later NOPASSWD rule), which blocked pairing on a passwordless host.
	if exec.CommandContext(ctx, sudoExecutable, "-n", "true").Run() == nil {
		return nil
	}
	// A recipe install (PB_RECIPE) never asks for a password, so it never hangs a CI job (PLAN F26).
	if os.Getenv("PB_RECIPE") != "" {
		return runtimeFailure(recipeNeedsRootMessage, errAdministratorApproval, errRecipeNeedsRoot)
	}
	command := exec.CommandContext(ctx, sudoExecutable, "-v")
	command.Stdin = stdin
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		return runtimeFailure("administrator approval was not granted", errAdministratorApproval, err, runtimeContextFailure(ctx))
	}
	return nil
}

func authorizeServiceInstall(ctx context.Context, executable string, request hostinstall.Request, stdin io.Reader, stdout, stderr io.Writer) error {
	return authorizeServiceOperation(ctx, executable, "install", request, stdout, stderr)
}

func authorizeServiceOperation(ctx context.Context, executable, operation string, request hostinstall.Request, stdout, stderr io.Writer) error {
	if !filepath.IsAbs(executable) {
		return hostinstall.ErrInvalidRequest
	}
	if operation != "install" && operation != "commit" && operation != "uninstall" {
		return hostinstall.ErrInvalidRequest
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	// The privileged step acts for this explicit caller only (InvokingUID never
	// reads SUDO_UID); it is set after sudo's environment reset.
	command := sudoCommand(ctx, "--", "/usr/bin/env",
		"PAPERBOAT_INVOKING_UID="+strconv.Itoa(os.Getuid()), executable, "__runtime-service", operation)
	command.Stdin = bytes.NewReader(payload)
	command.Stdout = stdout
	reason := &tailBuffer{limit: 2048}
	command.Stderr = io.MultiWriter(stderr, reason)
	if err := command.Run(); err != nil {
		if refused := sudoRefusal("Installing the Paperboat system service", err, reason.String()); refused != nil {
			return refused
		}
		return &privilegedStepError{Err: err, Output: reason.String()}
	}
	return nil
}

func canonicalUserHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("could not resolve an absolute user home directory")
	}
	home = filepath.Clean(home)
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil || resolved != home {
		return "", errors.New("user home directory must be canonical and non-symlinked")
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return "", errors.New("user home directory must exist")
	}
	return home, nil
}

// resolveUserShell picks the explicit shell, else $SHELL, else the account's login shell from the directory,
// else /bin/sh. Each source is consulted only when the earlier ones gave nothing usable, so a usable $SHELL never
// waits on directory services; the directory lookup is bounded by ctx (it hung setup when dscl/getent stalled).
func resolveUserShell(ctx context.Context, explicit string, getenv func(string) string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		return validateUserShell(explicit)
	}
	sources := []func() string{
		func() string {
			if getenv == nil {
				return ""
			}
			return strings.TrimSpace(getenv("SHELL"))
		},
		func() string { return loginShellLookup(ctx) },
		func() string { return "/bin/sh" },
	}
	for _, source := range sources {
		if candidate := source(); candidate != "" {
			if resolved, err := validateUserShell(candidate); err == nil {
				return resolved, nil
			}
		}
	}
	return "", errors.New("could not detect an executable login shell; use --shell")
}

func validateUserShell(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("shell must be an absolute canonical path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
		return "", errors.New("shell must be an executable regular file")
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("shell must be an executable regular file")
	}
	return resolved, nil
}

// loginShellLookup reads the account's login shell from the directory; replaced in tests.
var loginShellLookup = accountLoginShell

// loginShellTimeout bounds one directory lookup, so a stalled directory service cannot hang setup.
const loginShellTimeout = 5 * time.Second

func accountLoginShell(ctx context.Context) string {
	current, err := currentUnixUser()
	if err != nil || current.Username == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, loginShellTimeout)
	defer cancel()
	if runtime.GOOS == "darwin" {
		output, err := exec.CommandContext(ctx, "dscl", ".", "-read", "/Users/"+current.Username, "UserShell").Output()
		if err == nil {
			return strings.TrimSpace(strings.TrimPrefix(string(output), "UserShell:"))
		}
	}
	output, err := exec.CommandContext(ctx, "getent", "passwd", current.Username).Output()
	if err != nil {
		return ""
	}
	fields := strings.Split(strings.TrimSpace(string(output)), ":")
	if len(fields) != 7 {
		return ""
	}
	return fields[6]
}

type workerCommandInstallation struct {
	commandPath string
	backupPath  string
}

func installWorkerCommand(directory, artifact string) (installation *workerCommandInstallation, resultErr error) {
	if !filepath.IsAbs(directory) || !filepath.IsAbs(artifact) {
		return nil, bootstrap.ErrInvalid
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, err
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, runtimeFailure("Paperboat command directory is invalid", bootstrap.ErrInvalid, err)
	}
	commandPath := filepath.Join(directory, "pb")
	backupPath := filepath.Join(directory, fmt.Sprintf(".pb-backup-%d", time.Now().UnixNano()))
	previousExists := false
	if info, err = os.Lstat(commandPath); err == nil {
		if info.Mode()&os.ModeSymlink == 0 && (!info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0) {
			return nil, bootstrap.ErrInvalid
		}
		//paperboat:allow-source-policy atomic-replacement owner=runtime-bootstrap reason=command-backup-transition
		if err := os.Rename(commandPath, backupPath); err != nil {
			return nil, err
		}
		previousExists = true
	} else if !runtimeCausesOnly(err, os.ErrNotExist) {
		return nil, err
	}
	temporary := filepath.Join(directory, fmt.Sprintf(".pb-%d", time.Now().UnixNano()))
	if err := os.Symlink(artifact, temporary); err != nil {
		if previousExists {
			//paperboat:allow-source-policy atomic-replacement owner=runtime-bootstrap reason=failed-symlink-rollback
			return nil, runtimeFailure("publishing the Paperboat command or restoring its backup failed", err, os.Rename(backupPath, commandPath))
		}
		return nil, err
	}
	defer func() {
		if err := os.Remove(temporary); err != nil && !runtimeCausesOnly(err, os.ErrNotExist) {
			resultErr = withCleanup("removing the temporary Paperboat command failed", resultErr, err)
		}
	}()
	//paperboat:allow-source-policy atomic-replacement owner=runtime-bootstrap reason=command-symlink-activation
	if err := os.Rename(temporary, commandPath); err != nil {
		if previousExists {
			//paperboat:allow-source-policy atomic-replacement owner=runtime-bootstrap reason=activation-failure-rollback
			return nil, runtimeFailure("publishing the Paperboat command or restoring its backup failed", err, os.Rename(backupPath, commandPath))
		}
		return nil, err
	}
	if !previousExists {
		backupPath = ""
	}
	return &workerCommandInstallation{commandPath: commandPath, backupPath: backupPath}, nil
}

// Seams for the first-install rollback test.
var (
	removeUserDaemonService = localdaemon.RemoveCurrentUserService
	purgeFirstInstall       = func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
		_, err := runPurge(ctx, nil, stdin, stdout, stderr)
		return err
	}
)

// rollbackFirstInstall undoes a failed first pairing the way pb uninstall does: the user daemon, then the
// account's system runtime and, when no other account is installed, the machine guard. Only the narrow
// __runtime-service uninstall ran here before, which left paperboatd and the guard running (E2E G-08).
// ~/.local/bin/pb goes last, once the services are gone. The native uninstall inside the purge may already have
// removed it, so a failed cleanup names the pb that ran this pairing, which still exists.
func rollbackFirstInstall(ctx context.Context, executable string, command *workerCommandInstallation, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := errors.Join(removeUserDaemonService(ctx, executable), purgeFirstInstall(ctx, stdin, stdout, stderr)); err != nil {
		return runtimeFailure(fmt.Sprintf("removing the failed installation did not finish; run %s uninstall", executable), err)
	}
	if command == nil {
		return nil
	}
	return command.Rollback()
}

func (i *workerCommandInstallation) Commit() error {
	if i.backupPath == "" {
		return nil
	}
	return os.Remove(i.backupPath)
}

func (i *workerCommandInstallation) Rollback() error {
	removeErr := os.Remove(i.commandPath)
	if runtimeCausesOnly(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	if i.backupPath == "" {
		return removeErr
	}
	//paperboat:allow-source-policy atomic-replacement owner=runtime-bootstrap reason=explicit-command-rollback
	return errors.Join(removeErr, os.Rename(i.backupPath, i.commandPath))
}

func pathListContains(value, want string) bool {
	for _, entry := range filepath.SplitList(value) {
		if entry == want {
			return true
		}
	}
	return false
}

func reportInstallationFailure(ctx context.Context, material bootstrap.Material, stateRoot, stage string) error {
	return reportInstallationFailureWithClient(ctx, material, stateRoot, stage, &http.Client{Transport: httptransport.Default(), Timeout: 5 * time.Second})
}

func reportInstallationFailureWithClient(ctx context.Context, material bootstrap.Material, stateRoot, stage string, client *http.Client) (resultErr error) {
	identity, err := enrollment.LoadRuntimeIdentity(stateRoot, time.Now().UTC())
	if err != nil {
		return err
	}
	if identity.HelperID != material.HelperID || identity.EnvironmentID != material.EnvironmentID {
		return bootstrap.ErrInvalid
	}
	body, err := json.Marshal(struct {
		PairingID          string `json:"pairing_id"`
		HelperID           string `json:"helper_id"`
		HelperEnrollmentID string `json:"helper_enrollment_id"`
		Stage              string `json:"stage"`
	}{material.PairingID, material.HelperID, material.EnrollmentID, stage})
	if err != nil {
		return err
	}
	operationID := "install-failure-" + material.PairingID + "-" + stage
	proof, err := (enrollment.ProofSource{StateRoot: stateRoot}).Proof(ctx, operationID, http.MethodPost, "/v1/machine-installation-failures", body)
	if err != nil {
		return err
	}
	base := strings.TrimRight(material.ControlURL, "/") + "/v1/machine-installation-failures"
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, base, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+identity.Credential)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			resultErr = withCleanup("closing the installation failure response failed", resultErr, err)
		}
	}()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return runtimeFailure("installation failure report was rejected", runtimeHTTPFailure{status: response.StatusCode})
	}
	return nil
}

func reportInstallationFailureWithEnrollmentCredential(ctx context.Context, material bootstrap.Material, stage string) error {
	return reportInstallationFailureWithEnrollmentCredentialClient(ctx, material, stage, &http.Client{Transport: httptransport.Default(), Timeout: 5 * time.Second})
}

func reportInstallationFailureWithEnrollmentCredentialClient(ctx context.Context, material bootstrap.Material, stage string, client *http.Client) (resultErr error) {
	body, err := json.Marshal(struct {
		PairingID          string `json:"pairing_id"`
		HelperID           string `json:"helper_id"`
		HelperEnrollmentID string `json:"helper_enrollment_id"`
		Stage              string `json:"stage"`
	}{material.PairingID, material.HelperID, material.EnrollmentID, stage})
	if err != nil {
		return err
	}
	base := strings.TrimRight(material.ControlURL, "/") + "/v1/machine-installation-failures"
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, base, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+material.EnrollmentCredential)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			resultErr = withCleanup("closing the installation failure response failed", resultErr, err)
		}
	}()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return runtimeFailure("installation failure report was rejected", runtimeHTTPFailure{status: response.StatusCode})
	}
	return nil
}

type enrollmentClient interface {
	Enroll(context.Context, enrollment.Config) (enrollment.RuntimeIdentity, error)
}

// RecipeInstallPreflight refuses a recipe install that could not finish without a password, before
// the recipe session and machine exist: a refusal after them would use up a max_machines slot on
// every retry of a CI job (F26 device check, rcp-l8).
func RecipeInstallPreflight(ctx context.Context) error {
	if runningAsRoot() || exec.CommandContext(ctx, sudoExecutable, "-n", "true").Run() == nil {
		return nil
	}
	return errRecipeNeedsRoot
}

// RecipeNeedsRootMessage is the PLAN F26 text for a recipe install without root or passwordless sudo.
const RecipeNeedsRootMessage = recipeNeedsRootMessage
