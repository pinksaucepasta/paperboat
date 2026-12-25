//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
)

func runBootstrap(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("server", "", "Paperboat server URL")
	legacyToken := flags.String("enrollment-token", "", "dashboard enrollment token (deprecated; use --enrollment-token-file)")
	tokenFile := flags.String("enrollment-token-file", "", "absolute protected dashboard enrollment token file")
	name := flags.String("name", "", "User machine name")
	stateRoot := flags.String("state-root", "", "Paperboat runtime state directory")
	// The host child enrolls with the credential paperboatd gave it on stdin (contract A4) and installs nothing:
	// paperboatd is the one service.
	enrollOnly := flags.Bool("enroll-only", false, "enroll this machine and stop (pb daemon __host)")
	sshPortFlag := flags.Uint("ssh-port", 0, "loopback port of the SSH server already running here")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New("bootstrap accepts flags only")
	}

	if *sshPortFlag > 65535 {
		return errors.New("--ssh-port must be between 1 and 65535")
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
			// The host name's first label, as Tailscale: "Zoë's_Build.local" pairs as zoes-build.
			*name = machinename.FromHostname(detected)
		}
	}
	// A typed name becomes a valid machine name too (Tailscale rules). The server echoes the final name.
	*name = machinename.Sanitize(*name)
	account, err := usermode.CurrentAccount()
	if err != nil {
		return fmt.Errorf("could not resolve enrolled user: %w", err)
	}
	if account.Username == "" {
		return errors.New("could not resolve enrolled user")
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
	if !*enrollOnly && !NoSystemd() {
		// The enrollment below writes this user's runtime state inside statedir.UserDir(), which the install creates.
		if err := installForPairing(ctx, *serverURL); err != nil {
			return err
		}
	}
	identityStore, err := identity.Open(identity.Config{StateRoot: *stateRoot})
	if err != nil {
		return err
	}
	publicIdentityKey := base64.RawURLEncoding.EncodeToString(identityStore.Current().Public())
	pairingSSHUser, pairingSSHPort := unixBootstrapSSHFields(account.Username)
	if *sshPortFlag != 0 && pairingSSHUser != "" {
		pairingSSHPort = uint16(*sshPortFlag)
	}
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
	client, err := enrollment.NewClient(api.SharedTransport(), 15*time.Second)
	if err != nil {
		return failBootstrapBeforeRuntime(ctx, err, material, *stateRoot, "artifact_verification")
	}
	if err := checkpointBootstrapMaterial(*stateRoot, material, &resume); err != nil {
		return err
	}
	if resume.RuntimeReady {
		// The journal preserves its original binding, but expired one-shot
		// credentials must never be used to create a replacement runtime.
		material.ReuseIdentity = true
		material.EnrollmentCredential = ""
	}
	_, err = prepareUnixBootstrapRuntime(ctx, &material, *stateRoot, client, resume.RuntimeEnrolled, func() error {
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
	// ENV is set up beside the next steps; its result is shown once the machine is online
	// (finishPairEnvironment).
	environmentReady := make(chan error, 1)
	environmentCtx, stopEnvironment := context.WithCancel(ctx)
	defer stopEnvironment()
	if !*enrollOnly && !NoSystemd() {
		go func() {
			environmentReady <- hostruntime.PreparePairEnvironment(environmentCtx, *stateRoot, material.ControlURL, api.SharedTransport())
		}()
	}
	if err := ensurePairCredentials(ctx, *stateRoot, material.ControlURL); err != nil {
		return fmt.Errorf("persist machine control credential: %w", err)
	}
	settingUp.end(true)

	if *enrollOnly {
		return bootstrap.ClearResume(*stateRoot)
	}
	if NoSystemd() {
		// A container pairs and stops here: hostd runs in the foreground, so no service is installed.
		if err := bootstrap.ClearResume(*stateRoot); err != nil {
			return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
		}
		// Paperboat runs as this user's own daemon (root included), started detached from its unit file because
		// there is no systemd to start it.
		return startUserDaemonWithoutSystemd(ctx, stderr, *stateRoot)
	}
	// paperboatd's host child started before this enrollment existed: it starts again on the enrolled state.
	connecting := newPairStep(stderr, "Connecting to Paperboat...")
	connecting.spin()
	err = restartEnrolledHost(ctx, *stateRoot)
	connecting.end(err == nil)
	if err != nil {
		return &installationStageError{Stage: "daemon_readiness", Cause: err}
	}
	paired := namedReadyMessage(pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate), material.Alias)
	environment := newPairStep(stderr, "Setting up encrypted environment...")
	environment.spin()
	environmentErr := finishPairEnvironment(environmentReady, func() error {
		return hostruntime.PreparePairEnvironment(ctx, *stateRoot, material.ControlURL, api.SharedTransport())
	})
	environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
	if err := bootstrap.ClearResume(*stateRoot); err != nil {
		return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
	}
	return reportPairEnvironment(stdout, environmentErr, paired)
}

// installForPairing installs the one service with this pb when it is not installed yet (the privileged step asks
// for administrator approval); an installed computer keeps its service.
func installForPairing(ctx context.Context, serverURL string) error {
	installed, err := pairingInstalled()
	if err != nil || installed {
		return err
	}
	executable, source, err := installsource.Current()
	if err != nil {
		return err
	}
	_, err = InstallRunningBinary(ctx, executable, source, serverURL)
	return err
}

// restartEnrolledHost has paperboatd restart its host child and go online, and waits until the host is ready (it
// serves) and the server accepted the new host's first runtime observation, which marks the machine
// online there: a pair that says done shows the machine online in the console at once. A new enrollment ends the
// owner's `pb daemon stop`: a stopped machine that was revoked comes back through `pb login`, and its host child
// must run to serve the new enrollment. Each step the host gets to (stopped, a new hostd started, ready) gives the next one
// a new hostProgressWindow: on a slow disk (1.2 s a flush, an SD card) a host that was getting there took over 60 s in all,
// and the pair failed a second before it was online.
func restartEnrolledHost(ctx context.Context, stateRoot string) error {
	order := func(op adminapi.Op) error {
		ctx, cancel := context.WithTimeout(ctx, hostProgressWindow)
		defer cancel()
		_, err := adminCall(ctx, adminapi.Request{Op: op})
		return err
	}
	if err := order(adminapi.OpRestartHost); err != nil {
		return runtimeFailure("restarting the Paperboat host on the new enrollment failed; run `pb doctor`", err)
	}
	// The old host child has ended: only a receipt from a newer hostd shows the new host online.
	// shortcut: should the new host's hostd start before this read (ms of process start vs one file read), pair times
	// out instead of passing early; read the generation inside paperboatd's restart if that is ever seen.
	generation, err := hostruntime.WorkerGeneration(stateRoot)
	if err != nil {
		return runtimeFailure("reading this machine's host generation failed; run `pb doctor`", err)
	}
	if err := order(adminapi.OpOnline); err != nil {
		return runtimeFailure("bringing this machine online on the new enrollment failed; run `pb daemon start`", err)
	}
	hostStarted, hostReady := false, false // kept across polls: a status call cut by the deadline must not forget a ready host
	var first error                        // with the last one, what a timeout reports (readinessFailures)
	failed := 0
	deadline := time.Now().Add(hostProgressWindow)
	reached := func(step *bool, now bool) {
		if now && !*step {
			*step, deadline = true, time.Now().Add(hostProgressWindow)
		}
	}
	for {
		poll, stop := context.WithDeadline(ctx, deadline)
		response, err := adminCall(poll, adminapi.Request{Op: adminapi.OpStatus})
		stop()
		var status adminapi.Status
		if err == nil {
			err = json.Unmarshal(response.Result, &status)
		}
		reached(&hostReady, err == nil && status.HostReady)
		if current, bootErr := hostruntime.WorkerGeneration(stateRoot); bootErr == nil {
			reached(&hostStarted, current > generation)
		}
		if hostReady {
			var online bool
			if online, err = hostruntime.ServerHeartbeatAfter(stateRoot, generation); err == nil && online {
				return nil
			}
		}
		if err != nil {
			first = cmp.Or(first, err)
			failed++
		}
		wait, stop := context.WithDeadline(ctx, deadline)
		select {
		case <-wait.Done():
			stop()
			// The pending probe is named (old checkBootstrapWorkerReadyNamed) and tags the error report.
			seen := readinessFailures(first, cmp.Or(err, first), failed) // a clean last poll keeps the first failure
			if hostReady {
				return &readinessProbeError{Probe: probeServerHeartbeat, Err: runtimeFailure("the Paperboat server has not seen this machine online after enrollment; check its network and run `pb doctor`", seen, wait.Err())}
			}
			return &readinessProbeError{Probe: probeHelperHealth, Err: runtimeFailure("the Paperboat host did not become ready after enrollment; run `pb doctor`", seen, wait.Err())}
		case <-time.After(250 * time.Millisecond):
			stop()
		}
	}
}

// Seams: tests never install or call a real service.
var pairingInstalled = statedir.Installed

// hostProgressWindow is how long pairing waits for each step of the restarted host; a variable only so a test can shorten it.
var hostProgressWindow = daemonBindWindow

// bootstrapUpdaterReady verifies that the newly installed managed updater is
// actually serving its authenticated control socket before enrollment is
// reported complete. A machine runtime must not return with pb update/check
// pointing at a service that has not started yet.

// failBootstrapInstallation reports a failed re-pair (material.ReuseIdentity): the kept identity stays.
func failBootstrapInstallation(ctx context.Context, cause error, material bootstrap.Material, stateRoot, stage string) error {
	reportErr := reportInstallationFailure(ctx, material, stateRoot, stage)
	var clearErr error
	if reportErr == nil {
		// The server has moved this enrollment to retryable failure and will
		// require a new dashboard token. Remove the old verifier binding so
		// that replacement enrollment is not rejected as a token mismatch.
		clearErr = bootstrap.ClearResume(stateRoot)
	}
	return spentEnrollmentError(stage, material, reportErr, nil, errors.Join(cause, reportErr, clearErr))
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

// canonicalUserHome is the directory the account's home names, links resolved once: macOS root's home is below the
// /var link, and refusing it refused every root pairing.
func canonicalUserHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("could not resolve an absolute user home directory")
	}
	home, err = filepath.EvalSymlinks(filepath.Clean(home))
	if err != nil {
		return "", errors.New("user home directory must exist")
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return "", errors.New("user home directory must exist")
	}
	return home, nil
}

func reportInstallationFailure(ctx context.Context, material bootstrap.Material, stateRoot, stage string) error {
	return reportInstallationFailureWithClient(ctx, material, stateRoot, stage, &http.Client{Transport: api.SharedTransport(), Timeout: 5 * time.Second})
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
	return reportInstallationFailureWithEnrollmentCredentialClient(ctx, material, stage, &http.Client{Transport: api.SharedTransport(), Timeout: 5 * time.Second})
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
