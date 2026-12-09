//go:build windows

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"golang.org/x/sys/windows"
)

func windowsOpenSSHBootstrapConfig(config windowsopenssh.Config, _ string) windowsopenssh.Config {
	config.ServiceName = windowsopenssh.ServiceName
	config.ServiceSID = windowsopenssh.ServiceSID(config.ServiceName)
	config.StateRoot = filepath.Join(hostinstall.WindowsProgramDataRoot(), "ssh")
	// Keep the image pb's own service already runs (an installed pin after
	// install); only a machine without that service starts from the command
	// slot. A foreign service keeps the command slot, so setup still refuses it.
	if executable, err := hostinstall.WindowsManagedSSHServiceExecutable(config); err == nil {
		config.ServiceExecutable = executable
	} else if layout, err := service.DefaultLayout("windows"); err == nil {
		config.ServiceExecutable = layout.Binary
	}
	return config
}

func runBootstrap(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (resultErr error) {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("server", "", "Paperboat server URL")
	legacyToken := flags.String("enrollment-token", "", "dashboard enrollment token (deprecated; use --enrollment-token-file)")
	tokenFile := flags.String("enrollment-token-file", "", "absolute dashboard enrollment token file")
	name := flags.String("name", "", "User machine name")
	stateRoot := flags.String("state-root", "", "Paperboat runtime state directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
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
			// A token file is consumed as soon as the server accepts pairing.
			// Defer this error until after the local resume journal is checked;
			// otherwise a failed first install could never resume.
			token = ""
		}
	}
	aliasExplicit := strings.TrimSpace(*name) != ""
	if !aliasExplicit {
		// One-shot installers must never pause for input. Windows' computer
		// name is the default alias when the dashboard leaves it blank.
		if detected, detectErr := os.Hostname(); detectErr == nil {
			*name = machinename.FromHostname(detected)
		}
	}
	// Any hostname or typed name becomes a valid machine name (Tailscale rules).
	*name = machinename.Sanitize(*name)
	defaultStateRoot, err := helperconfig.DefaultStateRoot(os.Getenv)
	if err != nil {
		return err
	}
	if *stateRoot == "" {
		*stateRoot = defaultStateRoot
	} else if !strings.EqualFold(filepath.Clean(*stateRoot), defaultStateRoot) {
		return errors.New("custom Windows runtime state roots are not supported")
	}
	if !filepath.IsAbs(*stateRoot) || filepath.Clean(*stateRoot) != *stateRoot {
		return errors.New("Windows runtime state root is invalid")
	}
	runningPath, sourceIdentity, err := installsource.Current()
	if err != nil {
		return fmt.Errorf("inspect running Paperboat executable: %w", err)
	}
	account, err := user.Current()
	if err != nil || account.Username == "" {
		return errors.New("could not resolve enrolled Windows user")
	}
	sid, err := currentBootstrapSID()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return runtimeFailure("could not resolve enrolled Windows home", err)
	}
	identityStore, err := identity.Open(identity.Config{StateRoot: *stateRoot})
	if err != nil {
		return err
	}
	publicIdentityKey := base64.RawURLEncoding.EncodeToString(identityStore.Current().Public())
	resume, resumeErr := bootstrap.LoadResume(*stateRoot, *serverURL, publicIdentityKey, token, *name, serverclock.Now().UTC())
	if err := rejectFreshBootstrapOverEnrollment(identityStore, resumeErr); err != nil {
		return err
	}
	resumeExpired := runtimeCausesOnly(resumeErr, bootstrap.ErrResumeExpired)
	if runtimeCausesOnly(resumeErr, bootstrap.ErrResumeExpired) {
		if !resume.PairingStarted {
			if resume.AuthenticatedSetup {
				return bootstrap.ErrResumeExpired
			}
			if err := bootstrap.ClearResume(*stateRoot); err != nil {
				return fmt.Errorf("clear expired unpaired machine enrollment state: %w", err)
			}
			resumeErr = bootstrap.ErrResumeNotFound
		} else {
			// A paired verifier remains the only safe recovery binding after a
			// one-shot token is consumed. Keep the journal and ask the server to
			// renew/replay material for that verifier, even after local expiry.
			resumeErr = nil
		}
	}
	if runtimeCausesOnly(resumeErr, bootstrap.ErrResumeTokenRequired) {
		return errors.New("the previous Windows enrollment has not reached server pairing; provide the original enrollment token file to resume it")
	}
	if resumeErr != nil && !runtimeCausesOnly(resumeErr, bootstrap.ErrResumeNotFound) {
		return resumeErr
	}
	if runtimeCausesOnly(resumeErr, bootstrap.ErrResumeNotFound) && tokenFileErr != nil {
		return runtimeFailure(tokenFileErr.Error(), tokenFileErr)
	}
	// Reusable means the bound identity can prove a renewal, including after
	// expiry. Reuse material is always passed through the renewing token source
	// below before it is treated as ready for machine-control bootstrap.
	_, reusableIdentityErr := enrollment.LoadRuntimeIdentityForRenewal(*stateRoot, time.Now().UTC())
	sshConfig := windowsopenssh.DefaultConfig(nil)
	sshConfig = windowsOpenSSHBootstrapConfig(sshConfig, "")
	if err := checkWindowsBootstrapSSHPort(ctx, sshConfig); err != nil {
		return err
	}
	if runtimeCausesOnly(resumeErr, bootstrap.ErrResumeNotFound) {
		verifier := make([]byte, 32)
		if _, err := rand.Read(verifier); err != nil {
			return err
		}
		config := bootstrap.Config{ServerURL: *serverURL, EnrollmentToken: token, Alias: *name, AliasExplicit: aliasExplicit, WorkspaceRoot: home, Verifier: base64.RawURLEncoding.EncodeToString(verifier), PublicIdentityKey: publicIdentityKey, RuntimeVersions: map[string]string{"pb": sourceIdentity.Version}, SSHUser: windowsAccountName(account.Username), SSHPort: sshConfig.Port, CanReuseRuntimeIdentity: reusableIdentityErr == nil}
		resume = bootstrap.NewResumeRecord(*serverURL, publicIdentityKey, token, *name, config.Verifier, time.Now().UTC().Add(15*time.Minute))
		resume.AliasExplicit = aliasExplicit
		if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
			return fmt.Errorf("persist machine enrollment resume state: %w", err)
		}
	}
	var material bootstrap.Material
	if resume.Material != nil && !resumeExpired {
		material = *resume.Material
	} else {
		config := bootstrap.Config{ServerURL: resume.ServerURL, EnrollmentToken: token, Alias: resume.Alias, AliasExplicit: resume.AliasExplicit, WorkspaceRoot: home, Verifier: resume.Verifier, PublicIdentityKey: publicIdentityKey, RuntimeVersions: map[string]string{"pb": sourceIdentity.Version}, SSHUser: windowsAccountName(account.Username), SSHPort: sshConfig.Port, CanReuseRuntimeIdentity: reusableIdentityErr == nil, ReplacesMachineID: bootstrap.LoadReplacement(time.Now())}
		var resuming *pairStep
		if resume.PairingStarted {
			resuming = newPairStep(stderr, "Resuming one-shot machine enrollment...")
			resuming.spin()
		}
		// Poll before creating a pairing whenever a journal exists. This closes
		// the crash window where CreatePairing committed on the server but the
		// client lost its response or could not persist the returned Pairing.
		if resume.AuthenticatedSetup {
			material, err = recoverAuthenticatedSetupMaterial(ctx, config, resume, resumeExpired, defaultOneShotResumeOperations())
		} else if resumeExpired {
			material, err = bootstrap.RecoverMaterial(ctx, config, resume.RuntimeEnrolled)
		} else {
			material, err = bootstrap.WaitForMaterial(ctx, config, resume.PairingExpiresAt, 2*time.Second)
		}
		if resuming != nil {
			// No installation yet is not a failure of the resume: a new pairing follows.
			resuming.end(err == nil || bootstrap.OnlyOutcome(err, bootstrap.ErrInstallationUnavailable))
		}
		if !resume.AuthenticatedSetup && bootstrap.OnlyOutcome(err, bootstrap.ErrInstallationUnavailable) {
			if resumeExpired && resume.PairingStarted {
				// Never replace an expired paired journal with a new enrollment.
				// Its verifier is the durable recovery binding for the server-issued
				// machine and account.
				return bootstrap.ErrResumeExpired
			}
			if resume.RequiresEnrollmentTokenForRetry(token) {
				return bootstrap.ErrResumeTokenRequired
			}
			resume.PairingStarted = true
			if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
				return fmt.Errorf("persist machine pairing state: %w", err)
			}
			pairing, pairErr := bootstrap.CreatePairing(ctx, config)
			if pairErr != nil {
				// Keep the journal on every pairing error. A network or malformed
				// response can occur after the server has committed the one-shot
				// pairing, and the next run must poll the same verifier first.
				return pairErr
			}
			resume.PairingExpiresAt = pairing.ExpiresAt
			if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
				return fmt.Errorf("persist machine pairing state: %w", err)
			}
			if *tokenFile != "" && tokenFileErr == nil {
				if err := bootstrap.ConsumeEnrollmentTokenFile(*tokenFile); err != nil {
					return fmt.Errorf("consume enrollment token file: %w", err)
				}
			}
			completing := newPairStep(stderr, "Completing one-shot machine enrollment...")
			completing.spin()
			material, err = bootstrap.WaitForMaterial(ctx, config, pairing.ExpiresAt, 2*time.Second)
			completing.end(err == nil)
		}
		if err != nil {
			return err
		}
		if resume.Material != nil {
			if err := bootstrap.ValidateRecoveredMaterial(*resume.Material, material, resume.RuntimeEnrolled); err != nil {
				return err
			}
			if resume.ClientInstalled && !sameBoundClientSession(resume.Material.ClientSession, material.ClientSession) {
				return bootstrap.ErrResumeBinding
			}
			if resume.ClientInstalled && !sameClientCredentials(resume.Material.ClientSession, material.ClientSession) {
				resume.ClientInstalled = false
			}
		}
		if resume.AuthenticatedSetup {
			if err := bootstrap.ValidateAuthenticatedSetupMaterial(resume, material); err != nil {
				return err
			}
		}
		resume.PairingStarted = true
		resume.Material = &material
		if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
			return fmt.Errorf("persist machine enrollment material: %w", err)
		}
	}
	if *tokenFile != "" && tokenFileErr == nil {
		if err := bootstrap.ConsumeEnrollmentTokenFile(*tokenFile); err != nil {
			return fmt.Errorf("consume enrollment token file: %w", err)
		}
	}
	if resume.AuthenticatedSetup {
		if err := bootstrap.ValidateAuthenticatedSetupMaterial(resume, material); err != nil {
			return err
		}
	}
	// Each enrollment initializes its CLI profile and durable runtime.
	if shouldInstallBootstrapCLI(material) && !resume.ClientInstalled {
		if err := installBootstrapCLI(ctx, material.ClientSession, *serverURL); err != nil {
			return fmt.Errorf("initialize Paperboat CLI session: %w", err)
		}
		resume.ClientInstalled = true
		if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
			return fmt.Errorf("persist CLI enrollment progress: %w", err)
		}
	}
	if err := saveBootstrapRegistration(identityStore, *serverURL, material, windowsAccountName(account.Username), sshConfig.Port); err != nil {
		return fmt.Errorf("save machine registration: %w", err)
	}
	if !shouldInstallBootstrapRuntime(material) {
		return errors.New("enrollment does not contain a managed runtime identity")
	}
	if err := prepareInstalledBootstrapListener(ctx, *stateRoot, &material, &resume, sid); err != nil {
		return err
	}
	artifactPath, err := prepareWindowsBootstrapRuntime(ctx, material.ReuseIdentity, resume.RuntimeEnrolled, func(ctx context.Context) error {
		return ensureWindowsRuntimeEnrollment(ctx, material, *stateRoot)
	}, func() error {
		resume.RuntimeEnrolled = true
		if err := bootstrap.SaveResume(*stateRoot, resume); err != nil {
			return fmt.Errorf("persist runtime enrollment progress: %w", err)
		}
		return nil
	}, func(ctx context.Context) error {
		if err := ensureWindowsMachineControl(ctx, material, *stateRoot); err != nil {
			return fmt.Errorf("persist machine control credential: %w", err)
		}
		return nil
	}, func(ctx context.Context) (string, error) {
		if err := sourceIdentity.Verify(runningPath); err != nil {
			return "", err
		}
		return runningPath, nil
	})
	if err != nil {
		return err
	}

	request := hostinstall.Request{Schema: hostinstall.SchemaV1, Platform: runtime.GOOS, User: windowsAccountName(account.Username), Group: "Paperboat", OwnerSID: sid, Executable: artifactPath, Artifact: hostinstall.InstallationTarget(sourceIdentity), Source: sourceIdentity, Home: home, Path: os.Getenv("PATH"), StateRoot: *stateRoot, WorkspaceRoot: home, ControlURL: material.ControlURL, UserMachineID: material.UserMachineID, Shell: filepath.Join(os.Getenv("WINDIR"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), HelperListenAddress: material.HelperListenAddress}
	if err := hostinstall.ValidateFresh(request); err != nil {
		return fmt.Errorf("validate Windows host installation request: %w", err)
	}
	fmt.Fprintln(stderr, "Requesting administrator approval to install Paperboat Windows services") // the live install step follows at once
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve Paperboat executable for administrator approval: %w", err)
	}
	// The one-shot installer invokes pb from the active installed slot. Windows
	// keeps that image open, so the elevated commit process must run from a
	// separate copy before it rotates the active slot.
	// The runtime state root is protected for credential custody and may be
	// unreadable to an elevated administrator token. Stage the elevation copy
	// in the user's temporary directory instead; it is still removed before
	// bootstrap returns and never becomes an installed runtime artifact.
	//paperboat:allow-source-policy atomic-replacement owner=windows-host-bootstrap reason=isolated-elevation-copy

	elevatedPath, cleanup, err := stageWindowsElevationExecutable(executable)
	if err != nil {
		return err
	}
	defer func() {
		if err := cleanup(); err != nil {
			resultErr = withCleanup("machine setup finished or failed, but removing its temporary executable failed", resultErr, err)
		}
	}()

	// A live step (G-33: 36 s with nothing new here). The UAC prompt is its own secure desktop, so the console can
	// keep spinning; the elevation bridge's own "still working" lines are off while the step reports progress.
	// When Paperboat installs OpenSSH here, that part is its own labeled step, read from the files it leaves.
	sshDefaults := windowsopenssh.DefaultConfig(nil)
	phases := windowsServicePhases(filepath.Join(sshDefaults.InstallRoot, "sshd.exe"), sshDefaults.InstallRoot, sshDefaults.InstallRecordPath)
	restoreProgress := elevation.SuppressProgress()
	installErr := runPhasedStep(stderr, phases, 250*time.Millisecond, func() error {
		return elevation.RunRuntimeService(ctx, elevatedPath, elevation.ActionInstallCommit, request)
	})
	restoreProgress()
	if installErr != nil {
		return fmt.Errorf("install Paperboat Windows host runtime: %w", installErr)
	}
	environment := newPairStep(stderr, "Setting up encrypted environment...")
	environment.spin()
	environmentErr := hostruntime.PreparePairEnvironment(ctx, *stateRoot, material.ControlURL, httptransport.Default())
	environment.endPending(environmentErr != nil) // pending ENV is not a pairing failure
	if err := bootstrap.ClearResume(*stateRoot); err != nil {
		return fmt.Errorf("clear completed machine enrollment resume state: %w", err)
	}
	ready := "Paperboat Windows machine runtime is installed. It will resume after reboot."
	if material.Alias != "" {
		ready = namedReadyMessage(pairedReadyMessage, material.Alias)
	}
	return reportPairEnvironment(stdout, environmentErr, ready)
}

func ensureWindowsRuntimeEnrollment(ctx context.Context, material bootstrap.Material, stateRoot string) error {
	now := time.Now().UTC()
	runtimeIdentity, loadErr := enrollment.LoadRuntimeIdentity(stateRoot, now)
	renewableIdentity := runtimeIdentity
	renewalLoadErr := loadErr
	if loadErr != nil {
		renewableIdentity, renewalLoadErr = enrollment.LoadRuntimeIdentityForRenewal(stateRoot, now)
	}
	action, err := planRuntimeEnrollment(runtimeIdentity, loadErr, renewableIdentity, renewalLoadErr, material)
	if err != nil {
		return err
	}
	switch action {
	case runtimeEnrollmentReuse:
		return nil
	case runtimeEnrollmentRenew:
		source, sourceErr := enrollment.NewRenewingTokenSource(enrollment.RenewingTokenConfig{
			ControlURL: material.ControlURL,
			StateRoot:  stateRoot,
			Transport:  httptransport.Default(),
			Timeout:    15 * time.Second,
			OperationID: func() (string, error) {
				id, err := uuid.NewRandom()
				if err != nil {
					return "", err
				}
				return "operation_" + id.String(), nil
			},
		})
		if sourceErr != nil {
			return sourceErr
		}
		if _, err = source.Token(ctx); err != nil {
			return err
		}
		readyIdentity, readyErr := enrollment.LoadRuntimeIdentity(stateRoot, time.Now().UTC())
		if readyErr != nil || !runtimeIdentityMatches(readyIdentity, material) {
			return errors.New("renewed runtime identity is unavailable or mismatched")
		}
		return nil
	case runtimeEnrollmentEnroll:
		client, clientErr := enrollment.NewClient(nil, 15*time.Second)
		if clientErr != nil {
			return clientErr
		}
		_, err = client.Enroll(ctx, enrollment.Config{ControlURL: material.ControlURL, StateRoot: stateRoot, EnrollmentCredential: material.EnrollmentCredential})
		return err
	default:
		return errors.New("runtime enrollment action is invalid")
	}
}

func ensureWindowsMachineControl(ctx context.Context, material bootstrap.Material, stateRoot string) error {
	// Persist the enrolled machine control credential before its service starts.
	source, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: material.ControlURL, StateRoot: stateRoot, Timeout: 15 * time.Second})
	if err != nil {
		return err
	}
	_, err = source.EnsureInitial(ctx)
	return err
}

func currentBootstrapSID() (string, error) {
	token := windows.GetCurrentThreadEffectiveToken()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return "", runtimeFailure("could not resolve enrolled Windows SID", err)
	}
	return user.User.Sid.String(), nil
}
func windowsAccountName(value string) string {
	value = filepath.Base(value)
	if value == "." || value == string(filepath.Separator) || value == "" {
		return "Paperboat"
	}
	return value
}
func windowsArtifactHTTPClient() *http.Client {
	return &http.Client{Transport: httptransport.Default(), Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// RecipeInstallPreflight refuses a recipe install that is not elevated, before the recipe session:
// it would otherwise wait on approval prompts nobody can answer and fail late (Windows test machine, a standard
// user: 79 s, then "could not access local files"). An administrator over SSH is already elevated.
func RecipeInstallPreflight(context.Context) error {
	if recipeProcessElevated() {
		return nil
	}
	return errRecipeNeedsRoot
}

var recipeProcessElevated = func() bool { return windows.GetCurrentProcessToken().IsElevated() }

// RecipeNeedsRootMessage is the recipe install text of cli/tools/install.ps1 for the same refusal.
const RecipeNeedsRootMessage = `Installing needs an administrator PowerShell. Start PowerShell with "Run as administrator" (or connect over SSH as an administrator) and run the command again. Recipe installs never show an approval prompt, so they never hang a CI job.`
