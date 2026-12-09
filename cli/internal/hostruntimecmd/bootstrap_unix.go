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

	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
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
	tokenFile := flags.String("enrollment-token-file", "", "absolute protected dashboard enrollment token file")
	name := flags.String("name", "", "User machine name")
	shell := flags.String("shell", "", "Absolute login shell (default: auto-detect)")
	stateRoot := flags.String("state-root", "", "Paperboat runtime state directory")
	// The host child enrolls with the credential paperboatd gave it on stdin (contract A4) and installs nothing:
	// paperboatd is the one service.
	enrollOnly := flags.Bool("enroll-only", false, "enroll this machine and stop (pb daemon __host)")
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
			*name = detected
		}
	}
	// Any hostname or typed name becomes a valid machine name (Tailscale rules):
	// "Zoë's_Build.local" pairs as zoes-build-local. The server echoes the final name.
	*name = machinename.Sanitize(*name)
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
	if err := prepareBootstrapListener(*stateRoot, &material, &resume, strconv.Itoa(uid)); err != nil {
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
	err = restartEnrolledHost(ctx)
	connecting.end(err == nil)
	if err != nil {
		return &installationStageError{Stage: "daemon_readiness", Cause: err}
	}
	paired := namedReadyMessage(pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate), material.Alias)
	environment := newPairStep(stderr, "Setting up encrypted environment...")
	environment.spin()
	environmentErr := hostruntime.PreparePairEnvironment(ctx, *stateRoot, material.ControlURL, httptransport.Default())
	environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
	if err := bootstrap.ClearResume(*stateRoot); err != nil {
		return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
	}
	return reportPairEnvironment(stdout, environmentErr, paired)
}

// installForPairing installs the one service with this pb when it is not installed yet (the privileged step asks
// for administrator approval); an installed computer keeps its service.
func installForPairing(ctx context.Context, serverURL string) error {
	installed, err := statedir.Installed()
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

// restartEnrolledHost has paperboatd restart its host child and waits until it is ready (its work socket listens).
func restartEnrolledHost(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, daemonBindWindow)
	defer cancel()
	if _, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpRestartHost}); err != nil {
		return runtimeFailure("restarting the Paperboat host on the new enrollment failed; run `pb doctor`", err)
	}
	for {
		response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
		var status adminapi.Status
		if err == nil && json.Unmarshal(response.Result, &status) == nil && status.HostReady {
			return nil
		}
		select {
		case <-ctx.Done():
			return runtimeFailure("the Paperboat host did not become ready after enrollment; run `pb doctor`", err, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

var adminCall = adminapi.Call

// bootstrapUpdaterReady verifies that the newly installed managed updater is
// actually serving its authenticated control socket before enrollment is
// reported complete. A machine runtime must not return with pb update/check
// pointing at a service that has not started yet.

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
