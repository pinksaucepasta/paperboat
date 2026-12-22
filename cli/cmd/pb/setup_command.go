package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/devicedetect"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/recoverykey"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
)

func privilegedServiceOperationCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "__runtime-service",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(command *cobra.Command, args []string) error {
			code := hostruntimecmd.Execute(command.Context(), append([]string{"service"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func pairCommand() *cobra.Command {
	command := &cobra.Command{
		Use:     "pair [pbr_…]",
		Short:   "Pair this machine from a recipe token or a one-shot enrollment token",
		Example: "  pb pair pbr_k7f3q9xa2m_...\n  PB_RECIPE=pbr_k7f3q9xa2m_... pb pair\n  pb pair --enrollment-token-file /root/pb-token",
		Args:    commandArgs(cobra.MaximumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			// Before a re-pair wipes the old setup, the identity is written or a recipe is bound.
			if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
				return err
			}
			jsonOutput, _ := command.Flags().GetBool("json")
			enrollmentToken, _ := command.Flags().GetString("enrollment-token")
			enrollmentFile, _ := command.Flags().GetString("enrollment-token-file")
			recipeToken, fromRecipe, err := recipeTokenFromPair(args, strings.TrimSpace(enrollmentToken+enrollmentFile) != "")
			if err != nil {
				return err
			}
			if fromRecipe {
				// The host child enrolls into the machine's own state (paperboatd's layout): another root cannot apply.
				if stateRoot, _ := command.Flags().GetString("state-root"); strings.TrimSpace(stateRoot) != "" {
					return localArgumentError("--state-root does not apply to a recipe pairing: the machine's state is where Paperboat is installed; run pb pair again without it")
				}
				name, _ := command.Flags().GetString("name")
				return recipePair(actionContext(command, nil), recipeToken, strings.TrimSpace(name))
			}
			stateRoot, err := command.Flags().GetString("state-root")
			if err != nil {
				return err
			}
			if stateRoot == "" {
				stateRoot = statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
			}
			if stateRoot == "" {
				stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
				if err != nil {
					return err
				}
			}
			// A fresh pairing with no server URL fails before the machine identity (and its state) is created.
			if err := pairServerURLBeforeIdentity(command, stateRoot); err != nil {
				return err
			}
			identityStore, err := identity.Open(identity.Config{StateRoot: stateRoot})
			if err != nil {
				return fmt.Errorf("open machine identity: %w", err)
			}
			registration, err := identityStore.Registration()
			if err == nil && registration.MachineID != "" && pairTokenGiven(command) {
				// A new pairing token re-pairs an enrolled computer, as `tailscale up --authkey` (user decision 12-07): the old
				// enrollment is replaced with no flag or prompt, and one line names what it leaves. Nothing is wiped until the
				// token can be read and the computer's server answers, and the re-pair keeps that server.
				if err := pairTokenReadable(command); err != nil {
					return err
				}
				// The computer keeps its server: another --server is refused before anything changes, as before.
				if flag := command.Flags().Lookup("server"); flag != nil {
					if given := strings.TrimSpace(flag.Value.String()); given == "" {
						if err := command.Flags().Set("server", registration.ServerURL); err != nil {
							return err
						}
					} else if normalized, err := pairPreflightServerURL(given); err != nil {
						return err
					} else if normalized != registration.ServerURL {
						return errors.New("this machine is set up for a different Paperboat server")
					}
				}
				if err := installDependenciesOf(command.Context()).serverAnswers(command.Context(), registration.ServerURL); err != nil {
					return err
				}
				if err := repairOverEnrollment(command, registration); err != nil {
					return err
				}
				if identityStore, err = identity.Open(identity.Config{StateRoot: stateRoot}); err != nil {
					return fmt.Errorf("open machine identity: %w", err)
				}
				registration, err = identityStore.Registration()
				if err == nil && registration.MachineID != "" {
					// The wipe did not reach this registration (another state root, or a purge left in place): never pair
					// over it with the old identity.
					return errors.New("the old machine was removed, but its local registration in " + stateRoot + " could not be cleared; remove it (pb reset), then run pb pair again")
				}
			}
			fresh := onlyNotExistCause(err)
			if fresh {
				registration = identity.Registration{}
			}
			if err != nil {
				if fresh {
					err = nil
				} else {
					return fmt.Errorf("load machine registration: %w", err)
				}
			}
			serverURL, err := command.Flags().GetString("server")
			if err != nil {
				return err
			}
			serverURL = strings.TrimSpace(serverURL)
			if serverURL != "" {
				serverURL, err = pairPreflightServerURL(serverURL)
				if err != nil {
					return err
				}
				if !fresh && serverURL != registration.ServerURL {
					return errors.New("this machine is set up for a different Paperboat server")
				}
			}
			if fresh && serverURL == "" {
				serverURL = strings.TrimSpace(buildinfo.DefaultServerURL)
			}
			if fresh {
				// The server answered as the API in pairServerURLBeforeIdentity.
				if serverURL, err = pairPreflightServerURL(serverURL); err != nil {
					return err
				}
			}
			if fresh {
				token, _ := command.Flags().GetString("enrollment-token")
				tokenFile, _ := command.Flags().GetString("enrollment-token-file")
				if strings.TrimSpace(token) == "" && strings.TrimSpace(tokenFile) == "" {
					return localArgumentError("fresh pairing requires --enrollment-token or --enrollment-token-file")
				}
			}
			publicIdentityKey := base64.RawURLEncoding.EncodeToString(identityStore.Current().Public())
			if !fresh && registration.PublicIdentityKey != publicIdentityKey {
				return errors.New("machine setup identity does not match the current key; run `pb setup` to repair it")
			}
			if !fresh {
				serverURL = registration.ServerURL
			}
			arguments := []string{"bootstrap", "--server", serverURL}
			names := []string{"enrollment-token", "enrollment-token-file", "name", "state-root"}
			if runtime.GOOS == "windows" {
				// The account managed SSH trusts is confirmed on Windows only (Unix's sshd reads the user's own files).
				names = append(names, "account")
				if yes, _ := command.Flags().GetBool("yes"); yes {
					arguments = append(arguments, "--yes")
				}
			}
			for _, name := range names {
				value, err := command.Flags().GetString(name)
				if err != nil {
					return err
				}
				if strings.TrimSpace(value) != "" {
					arguments = append(arguments, "--"+name, value)
				}
			}
			operationOut, operationErr := command.OutOrStdout(), command.ErrOrStderr()
			var failureOutput boundedTailBuffer
			if jsonOutput {
				operationOut, operationErr = io.Discard, &failureOutput
			}
			code := authDependenciesOf(command.Context()).pairBootstrap(command.Context(), arguments, command.InOrStdin(), operationOut, operationErr)
			if code != 0 {
				if created, err := identityStore.Registration(); err == nil {
					pairingFailed(actionContext(command, nil), registration.MachineID, created.MachineID)
				}
				if jsonOutput {
					// The runtime writes one curated "pb: ..." failure line; JSON
					// callers need that cause instead of a generic native exit.
					return jsonFailureExitCodeError{code: code, message: runtimeFailureLine(failureOutput.String(), "Machine pairing failed.")}
				}
				return exitCodeError{code: code}
			}
			paired, err := identityStore.Registration()
			if err != nil {
				return fmt.Errorf("read paired machine registration: %w", err)
			}
			if err := finishMachineReplacement(actionContext(command, nil), paired.MachineID); err != nil {
				return err
			}
			warnings := installedTrustWarnings(command.Context(), command.ErrOrStderr(), true)
			trustPending := len(warnings) > 0
			warnings = append(warnings, managedSSHInstallWarnings()...)
			if jsonOutput {
				result := map[string]any{"machine_id": paired.MachineID, "environment_id": paired.EnvironmentID, "server_url": paired.ServerURL, "installation_generation": paired.InstallationGeneration}
				if trustPending {
					result["browser_https"] = "trust_pending"
				}
				if len(warnings) > 0 {
					result["warnings"] = warnings
				}
				return writeCLIJSON(command.OutOrStdout(), result)
			}
			for _, warning := range warnings {
				if _, err := fmt.Fprintln(command.ErrOrStderr(), warning); err != nil {
					return err
				}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	command.Flags().String("enrollment-token", "", "single-use pairing token")
	command.Flags().String("enrollment-token-file", "", "absolute protected file containing a single-use pairing token")
	command.Flags().String("name", "", "machine name")
	command.Flags().String("state-root", "", "runtime state directory")
	command.Flags().Bool("yes", false, "Windows, in an elevated terminal: trust the token's account for managed SSH without asking (needs --account)")
	command.Flags().String("account", "", "Windows: the account id --yes must match")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func setupCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "setup",
		Short: "Set up this machine for Paperboat",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			// Before OpenSSH is prepared or the machine is registered.
			if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
				return err
			}
			jsonOutput, _ := command.Flags().GetBool("json")
			operationOut, operationErr := command.OutOrStdout(), command.ErrOrStderr()
			if jsonOutput {
				operationOut, operationErr = io.Discard, io.Discard
			}
			var err error
			// --enroll-only: the host child adds this machine for a recipe bind (POST /v1/local/recipe/enroll) as the
			// login user. paperboatd is already the service, so nothing is installed and OpenSSH is its to prepare.
			enrollOnly, _ := command.Flags().GetBool("enroll-only")
			if runtime.GOOS == "windows" && !enrollOnly {
				sshPort, setupErr := installDependenciesOf(command.Context()).setupPrerequisites(command.Context())
				if setupErr != nil {
					return fmt.Errorf("prepare Windows OpenSSH: %w", setupErr)
				}
				if sshPort != 0 {
					if err := command.Flags().Set("ssh-port", strconv.Itoa(int(sshPort))); err != nil {
						return err
					}
				}
			}
			sshPortValue := uint(0)
			sshPortValue, err = command.Flags().GetUint("ssh-port")
			if err != nil || sshPortValue == 0 || sshPortValue > 65535 {
				return localArgumentError("--ssh-port must be between 1 and 65535")
			}

			account, err := usermode.CurrentAccount()
			if err != nil || strings.TrimSpace(account.Username) == "" {
				return commandPreparationFailure{step: prepareMachineUser, cause: err}
			}
			sshUser := bareWindowsAccountName(account.Username)
			ctx := actionContext(command, nil)
			client, err := installDependenciesOf(ctx.Context).setupBackend(ctx)
			if err != nil && signInCredentialsMissing(err) {
				// Signed out (a reset, a revoked computer): sign in here instead of stopping (user decision 12-07), then
				// set up as asked. A sign-in whose approval already added this computer has nothing left to set up.
				if err = setupSignInFirst(command); err != nil {
					return err
				}
				if setupComputerAdded(ctx) {
					return setupDoneBySignIn(command, jsonOutput)
				}
				client, err = installDependenciesOf(ctx.Context).setupBackend(ctx)
			}
			if err != nil {
				return err
			}
			stateRoot, err := command.Flags().GetString("state-root")
			if err != nil {
				return err
			}
			if stateRoot == "" {
				stateRoot = statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
			}
			if stateRoot == "" {
				stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
				if err != nil {
					return err
				}
			}
			identityStore, err := identity.Open(identity.Config{StateRoot: stateRoot})
			if err != nil {
				return fmt.Errorf("open machine identity: %w", err)
			}
			workspaceRoot, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("resolve workspace root: %w", err)
			}
			workspaceRoot = filepath.Clean(workspaceRoot)
			name, err := command.Flags().GetString("name")
			if err != nil {
				return err
			}
			aliasExplicit := strings.TrimSpace(name) != ""
			if !aliasExplicit {
				name, err = os.Hostname()
				if err != nil || strings.TrimSpace(name) == "" {
					return commandPreparationFailure{step: prepareMachineName, cause: err}
				}
				name = hostMachineName(name)
			}
			key := identityStore.Current()
			publicIdentityKey := base64.RawURLEncoding.EncodeToString(key.Public())
			inboxPath, err := inbox.DefaultPath()
			if err != nil {
				return fmt.Errorf("resolve Paperboat Inbox: %w", err)
			}
			previousRegistration, previousRegistrationErr := identityStore.Registration()
			hadPreviousRegistration := previousRegistrationErr == nil
			if previousRegistrationErr != nil && !errors.Is(previousRegistrationErr, os.ErrNotExist) {
				return fmt.Errorf("load machine registration: %w", previousRegistrationErr)
			}
			if hadPreviousRegistration {
				inboxPath = previousRegistration.InboxPath
			}
			if err := inbox.EnsurePath(inboxPath); err != nil {
				return fmt.Errorf("prepare Paperboat Inbox: %w", err)
			}
			d, err := buildDeps(ctx)
			if err != nil {
				return err
			}
			if hadPreviousRegistration && (previousRegistration.ServerURL != d.cfg.ServerURL || previousRegistration.PublicIdentityKey != publicIdentityKey) {
				return errors.New("existing machine registration belongs to a different server or identity; setup cannot replace it")
			}
			machine, err := client.SetupMachine(command.Context(), api.MachineSetupInput{
				Alias: strings.TrimSpace(name), Platform: runtime.GOOS, Architecture: runtime.GOARCH,
				DeviceType: devicedetect.Detect(), WorkspaceRoot: workspaceRoot, PublicIdentityKey: publicIdentityKey,
				RuntimeVersions: map[string]string{"pb": buildinfo.Version}, AliasExplicit: aliasExplicit,
			})
			if err != nil {
				if errors.Is(err, api.ErrUnauthenticated) {
					return err
				}
				// A final refusal changed nothing on the server: it is shown as the server said it (recipe_machine_exists:
				// a recipe install only adds new machines), not as "retry pb setup". Under a recipe pairing the host
				// child is told so, and puts the previous sign-in back.
				if setupRefused(err) {
					if enrollOnly {
						return enrollRefusal(command.OutOrStdout(), err)
					}
					return err
				}
				return setupFailure(err)
			}
			var priorRegistration *identity.Registration
			if hadPreviousRegistration {
				priorRegistration = &previousRegistration
			}
			if err := validateSetupMachineIdentity(machine, priorRegistration, publicIdentityKey); err != nil {
				return setupFailure(err)
			}
			registration := identity.Registration{
				ServerURL: d.cfg.ServerURL, MachineID: machine.ID, EnvironmentID: machine.EnvironmentID,
				PublicKeyID: key.ID, PublicIdentityKey: publicIdentityKey,
				InboxPath:              inboxPath,
				InstallationGeneration: machine.InstallationGeneration,
				UpdatedAt:              time.Now().UTC(),
			}
			if hadPreviousRegistration {
				registration.AccountID = previousRegistration.AccountID
				registration.SSHUser, registration.SSHPort = previousRegistration.SSHUser, previousRegistration.SSHPort
				if runtime.GOOS == "windows" {
					// SetupMachine's answer carries no SSH target and neither does GetUserMachine's for a personal
					// machine (a Windows test VM debug run: ssh nil, setup 409 with HOST\\user and the default port); the
					// inventory list does, but it is personal-only: a team-enrolled machine is read by id.
					registered, lookupErr := resolveRegisteredSSHTarget(machine.ID, machine.InstallationGeneration,
						func() ([]api.UserMachine, error) {
							return client.ListUserMachinesFiltered(command.Context(), url.Values{"q": {machine.Alias}})
						},
						func(id string) (api.UserMachine, error) { return client.GetUserMachine(command.Context(), id) })
					if lookupErr != nil {
						return setupFailure(fmt.Errorf("read the registered SSH target: %w", lookupErr))
					}
					keptUser, keptPort := keptWindowsSSHTarget(registered, sshUser, sshPortValue)
					if keptUser != sshUser && !sameWindowsAccount(keptUser, sshUser) {
						fmt.Fprintf(command.ErrOrStderr(), "Managed SSH stays registered for the account %s, not %s. Re-enroll this machine to change it.\n", keptUser, sshUser)
					}
					sshUser, sshPortValue = keptUser, keptPort
				}
			}

			if err := identityStore.SaveRegistration(registration); err != nil {
				return setupFailure(fmt.Errorf("save machine registration: %w", err))
			}
			if err := saveSetupMachineControl(command.Context(), client, identityStore, stateRoot, machine, key.ID); err != nil {
				return setupFailure(err)
			}
			if machine.Installation == nil {
				return setupFailure(errors.New("server did not return installation material"))
			}
			if err := installDependenciesOf(command.Context()).verifySetupSource(); err != nil {
				return setupFailure(fmt.Errorf("verify supplied installation executable: %w", err))
			}
			// An OS account managed SSH cannot target (a quote, comma, $, % or wildcard in its name) is set up
			// without managed SSH instead of failing setup (X-28); terminals, exec and files do not need it.
			if managedssh.ValidUsername(sshUser) {
				if _, err := client.RegisterManagedSSHTarget(command.Context(), machine.ID, uint64(machine.InstallationGeneration), sshUser, uint16(sshPortValue), newIdempotencyKey()); err != nil {
					return setupFailure(fmt.Errorf("register SSH target: %w", err))
				}
				registration.SSHUser, registration.SSHPort = sshUser, uint16(sshPortValue)
			} else {
				fmt.Fprintf(command.ErrOrStderr(), "Managed SSH is not set up for this OS account: its name has a character OpenSSH cannot carry. Terminals, exec and file transfers still work.\n")
			}
			if err := identityStore.SaveRegistration(registration); err != nil {
				return setupFailure(fmt.Errorf("save registered SSH target: %w", err))
			}
			resume, err := bootstrap.PrepareAuthenticatedSetupResume(stateRoot, d.cfg.ServerURL, publicIdentityKey, strings.TrimSpace(name), machine.ID, machine.InstallationGeneration, time.Now().UTC())
			if err != nil {
				if errors.Is(err, bootstrap.ErrResumeBinding) {
					return fmt.Errorf("machine setup cannot replace the protected unfinished installation: %w; run `pb bootstrap --state-root %s` to recover that installation before starting setup again", err, stateRoot)
				}
				return setupFailure(fmt.Errorf("prepare authenticated machine setup recovery: %w", err))
			}
			reusableIdentity, reusableIdentityErr := enrollment.LoadRuntimeIdentityForRenewal(stateRoot, time.Now().UTC())
			prepared, err := client.PrepareAuthenticatedMachineInstallation(command.Context(), machine.ID, resume.SetupOperationID, api.AuthenticatedMachineInstallationInput{
				Verifier: resume.Verifier, PublicIdentityKey: publicIdentityKey,
				InstallationGeneration: machine.InstallationGeneration,
				SSHUser:                sshUser, SSHPort: uint16(sshPortValue),
				CanReuseRuntimeIdentity: reusableIdentityErr == nil && reusableIdentity.MachineID == machine.ID && reusableIdentity.EnvironmentID == machine.ID,
			})
			if err != nil {
				return setupFailure(fmt.Errorf("prepare authenticated machine installation: %w", err))
			}
			resume.PairingStarted = true
			resume.PairingExpiresAt = prepared.ExpiresAt
			if err := bootstrap.SaveResume(stateRoot, resume); err != nil {
				return setupFailure(fmt.Errorf("persist authenticated machine installation: %w", err))
			}

			arguments := []string{"bootstrap", "--server", d.cfg.ServerURL, "--state-root", stateRoot, "--name", strings.TrimSpace(name)}
			if enrollOnly {
				arguments = append(arguments, "--enroll-only")
			}
			if code := hostruntimecmd.Execute(command.Context(), arguments, command.InOrStdin(), operationOut, operationErr); code != 0 {
				return setupFailure(exitCodeError{code: code})
			}
			return finishMachineSetup(command, client, identityStore, machine.ID, inboxPath, jsonOutput)
		},
		SilenceUsage: true, SilenceErrors: true,
	}
	command.Flags().String("name", "", "machine name")
	command.Flags().String("state-root", "", "runtime state directory")
	command.Flags().Uint("ssh-port", 22, "existing loopback sshd port")
	command.Flags().String("recovery-output", "", "new absolute file for the account recovery key")
	command.Flags().Bool("json", false, "print JSON")
	command.Flags().Bool("enroll-only", false, "add this machine without installing the service (pb daemon __host)")
	_ = command.Flags().MarkHidden("enroll-only")
	return command
}

// setupRefused reports a final refusal of POST /v1/machines/setup: a 4xx other than timeout and rate limit, after
// which the server committed nothing.
func setupRefused(err error) bool {
	var apiErr *api.APIError
	return errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status <= 499 && apiErr.Status != http.StatusRequestTimeout && apiErr.Status != http.StatusTooManyRequests
}

// enrollRefusal ends `pb setup --enroll-only` with the server's refusal in recipeenroll's contract: the sentence pb
// shows for it as the last stdout line, and exit code SetupRefusedExit.
func enrollRefusal(stdout io.Writer, refusal error) error {
	line := recipeenroll.SetupRefusal{Message: commandFailureMessage(refusal, classifyCommandFailure(refusal))}
	if err := json.NewEncoder(stdout).Encode(line); err != nil {
		return errors.Join(refusal, fmt.Errorf("report the refusal to the Paperboat service: %w", err))
	}
	return exitCodeError{code: recipeenroll.SetupRefusedExit}
}

// setupFailure keeps the unified machine and its durable setup operation intact.
// Installation owns restoration of a previously working service; retry resumes pairing.
func setupFailure(cause error) error {
	return setupFailureError{cause: cause}
}

func saveSetupMachineControl(ctx context.Context, client *api.Client, identityStore *identity.Store, stateRoot string, machine api.UserMachine, keyID string) error {
	// The running daemon's parts mint as soon as the registration above exists; one owner at a time, and a
	// credential one of them already saved for this registration is kept rather than superseded.
	release, err := machinecontrol.LockState(ctx, stateRoot)
	if err != nil {
		return fmt.Errorf("wait for the machine control credential: %w", err)
	}
	defer func() { _ = release() }()
	if _, err := identityStore.MachineControl(serverclock.Now().UTC(), 0); err == nil {
		return nil
	}
	operationID := newIdempotencyKey()
	controlBody, err := json.Marshal(struct {
		OperationID string `json:"operation_id"`
	}{operationID})
	if err != nil {
		return err
	}
	controlPath := "/v1/machines/" + machine.ID + "/control-credentials"
	proof, err := identityStore.MachineProof(operationID, http.MethodPost, controlPath, controlBody, serverclock.Now().UTC())
	if err != nil {
		return fmt.Errorf("prove machine identity: %w", err)
	}
	controlCredential, err := client.IssueMachineControlCredential(ctx, machine.ID, operationID, proof)
	if err != nil {
		return fmt.Errorf("issue machine control credential: %w", err)
	}
	if err := identityStore.SaveMachineControl(identity.MachineControl{
		MachineID: machine.ID, EnvironmentID: machine.EnvironmentID,
		InstallationGeneration: machine.InstallationGeneration, Credential: controlCredential.Credential,
		ExpiresAt: controlCredential.ExpiresAt, KeyID: keyID,
	}); err != nil {
		return fmt.Errorf("save machine control credential: %w", err)
	}
	return nil
}

func waitForAvailabilityObservation(ctx context.Context, client *api.Client, machineID string, current api.AvailabilityPolicy, timeout time.Duration) api.AvailabilityPolicy {
	if current.Status == "applied" && current.ObservedVersion == current.DesiredVersion && current.ObservedMode == current.DesiredMode {
		return current
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return current
		case <-ticker.C:
			machines, err := client.ListUserMachines(waitCtx)
			if err != nil {
				continue
			}
			for _, machine := range machines {
				if machine.ID != machineID || machine.Availability.DesiredVersion != current.DesiredVersion {
					continue
				}
				current = machine.Availability
				if current.Status == "applied" || current.Status == "unsupported" || current.Status == "error" || current.Status == "offline" {
					return current
				}
			}
		}
	}
}

func exportSetupRecoveryKey(command *cobra.Command) error {
	output, err := command.Flags().GetString("recovery-output")
	if err != nil || strings.TrimSpace(output) == "" {
		return err
	}
	output = strings.TrimSpace(output)
	if !filepath.IsAbs(output) {
		return localArgumentError("--recovery-output must be an absolute path")
	}
	ctx := actionContext(command, nil)
	_, store, profile, err := e2eeClient(ctx)
	if err != nil {
		return fmt.Errorf("machine setup completed, but recovery-key export failed: %w", err)
	}
	seed, err := store.ExportPeerAccountRootSeed(profile.Issuer, profile.Account.ID)
	if err != nil {
		return fmt.Errorf("machine setup completed, but recovery-key export failed: %w", err)
	}
	defer clear(seed)
	encoded, err := recoverykey.Encode(seed)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("machine setup completed, but create recovery-key file: %w", err)
	}
	if _, err = io.WriteString(file, encoded+"\n"); err != nil {
		_ = file.Close()
		return fmt.Errorf("machine setup completed, but write recovery-key file: %w", err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("machine setup completed, but close recovery-key file: %w", err)
	}
	if !jsonOutputRequested(command) {
		fmt.Fprintf(command.OutOrStdout(), "Recovery key written to %s\n", output)
	}
	return nil
}

// keptWindowsSSHTarget is the SSH user and port a re-run of setup registers on Windows: the target the SERVER holds for
// this machine's current installation (machine.CurrentSSH, never the local registration file, which a restored image or
// another process of the user can make stale). The managed port is not the user's choice there, and the server refuses
// a different user or port for a registered generation (HTTP 409 at RegisterManagedSSHTarget); pair registers the bare
// user name where user.Current() gives HOST\\user. Without a registered target the caller's values stand.
func keptWindowsSSHTarget(registered api.MachineSSH, user string, port uint) (string, uint) {
	if registered.OSUser != "" && registered.Port != 0 {
		return registered.OSUser, uint(registered.Port)
	}
	return user, port
}

// bareWindowsAccountName drops the HOST\ or DOMAIN\ prefix of user.Current()'s Windows name, the rule token pairing
// already uses (windowsAccountName, hostruntimecmd/bootstrap_windows.go): OpenSSH 9.6+ refuses a backslash in a
// command-line user ("remote username contains invalid characters", valid_ruser in ssh.c), and Windows OpenSSH
// signs the account in by its bare name.
func bareWindowsAccountName(username string) string {
	return username[strings.LastIndex(username, `\`)+1:]
}

// sameWindowsAccount compares a registered bare user name with user.Current()'s HOST\\user form.
func sameWindowsAccount(registered, current string) bool {
	return strings.EqualFold(registered, bareWindowsAccountName(current))
}

// registeredSSHTargetIn finds the machine in the inventory list and returns its registered target; found says
// whether the machine was listed at all (the list is personal-only).
func registeredSSHTargetIn(machines []api.UserMachine, id string, generation int64) (api.MachineSSH, bool) {
	for _, listed := range machines {
		if listed.ID == id {
			return registeredSSHTarget(listed, generation), true
		}
	}
	return api.MachineSSH{}, false
}

// resolveRegisteredSSHTarget is the target the server holds for this installation: from the personal inventory list,
// else, for a machine the list does not carry (team-enrolled), from the by-id read that covers every workspace.
func resolveRegisteredSSHTarget(id string, generation int64, list func() ([]api.UserMachine, error), get func(string) (api.UserMachine, error)) (api.MachineSSH, error) {
	machines, err := list()
	if err != nil {
		return api.MachineSSH{}, err
	}
	if target, found := registeredSSHTargetIn(machines, id, generation); found {
		return target, nil
	}
	listed, err := get(id)
	if err != nil {
		return api.MachineSSH{}, err
	}
	return registeredSSHTarget(listed, generation), nil
}

// registeredSSHTarget is the SSH target the server holds for this installation generation, or none: a target of
// another generation is replaced by the registration setup makes, a target of this one is kept.
func registeredSSHTarget(machine api.UserMachine, generation int64) api.MachineSSH {
	if machine.SSH != nil && generation >= 1 && machine.SSH.TargetGeneration == uint64(generation) {
		return *machine.SSH
	}
	return api.MachineSSH{}
}

// hostMachineName is the machine name a hostname gives, exactly as bootstrap does: its first label, sanitized like
// Tailscale ("Zoë's_Build.local" becomes zoes-build).
func hostMachineName(host string) string { return machinename.FromHostname(host) }

// setupSignInFirst runs pb login with this command's global options and output.
func setupSignInFirst(command *cobra.Command) error {
	args := []string{"login"}
	for _, name := range []string{"config", "server", "workspace"} {
		if value, err := command.Flags().GetString(name); err == nil && value != "" {
			args = append(args, "--"+name, value)
		}
	}
	// Never --json: setup's own JSON result is what its caller reads; the sign-in link goes to stderr.
	login := newRootCommand()
	login.SetArgs(args)
	login.SetOut(command.ErrOrStderr())
	login.SetErr(command.ErrOrStderr())
	login.SetIn(command.InOrStdin())
	return login.ExecuteContext(command.Context())
}

// setupComputerAdded reports whether this computer is now a machine of the account (its local identity has one).
func setupComputerAdded(ctx *command.Context) bool {
	// Another server or state root is a different target than the default identity login added: set it up as asked.
	if ctx.String("server") != "" || ctx.String("state-root") != "" {
		return false
	}
	cfg, err := config.Load(ctx.String("config"))
	if err != nil {
		return false
	}
	machineID, err := authDependenciesOf(ctx.Context).localMachineID(cfg)
	return err == nil && machineID != ""
}

// setupDoneBySignIn reports a setup the sign-in already completed, and names the options it did not apply.
func setupDoneBySignIn(command *cobra.Command, jsonOutput bool) error {
	unapplied := []string{}
	for _, name := range []string{"name", "ssh-port", "recovery-output"} {
		if flag := command.Flags().Lookup(name); flag != nil && flag.Changed {
			unapplied = append(unapplied, "--"+name)
		}
	}
	if jsonOutput {
		return writeCLIJSON(command.OutOrStdout(), map[string]any{"set_up": true, "added_by_sign_in": true, "not_applied": unapplied})
	}
	message := "This computer was added when you signed in; setup is complete."
	if len(unapplied) > 0 {
		message += " Not applied: " + strings.Join(unapplied, ", ") + "; rename it with pb machine rename if needed."
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), message)
	return err
}

// pairTokenReadable reads the token (file) a re-pair will use, so a mistyped or unreadable one never wipes a working
// enrollment first.
func pairTokenReadable(command *cobra.Command) error {
	if tokenFile, _ := command.Flags().GetString("enrollment-token-file"); strings.TrimSpace(tokenFile) != "" {
		token, err := bootstrap.ReadEnrollmentTokenFile(strings.TrimSpace(tokenFile))
		if err != nil {
			return fmt.Errorf("read the enrollment token file; this computer's current enrollment was left as it is: %w", err)
		}
		if strings.TrimSpace(token) == "" {
			return localArgumentError("the enrollment token file is empty; this computer's current enrollment was left as it is")
		}
	}
	return nil
}

func pairTokenGiven(command *cobra.Command) bool {
	token, _ := command.Flags().GetString("enrollment-token")
	tokenFile, _ := command.Flags().GetString("enrollment-token-file")
	return strings.TrimSpace(token) != "" || strings.TrimSpace(tokenFile) != ""
}

// repairOverEnrollment removes this computer's current enrollment before a new token pairs it. The old record stays on
// its account (the new token may belong to another account or team, which cannot retire it); only administrator-rights
// failures of the system runtime are tolerated, as when login re-adds a removed computer.
func repairOverEnrollment(command *cobra.Command, old identity.Registration) error {
	leaving := "machine " + old.MachineID
	configPath, _ := command.Flags().GetString("config")
	if cfg, err := config.Load(configPath); err == nil {
		if store, err := config.ProfileStoreFor(cfg); err == nil {
			if profile, err := store.Load(old.ServerURL); err == nil {
				if who := firstNonEmpty(profile.Account.Email, profile.Account.DisplayName, profile.Account.ID); who != "" {
					leaving = who + " (machine " + old.MachineID + ")"
				}
				// A team-managed machine leaves its team: name it (machineWorkspaceSummary says "Personal" or the teams).
				if where := machineWorkspaceSummary(command.Context(), store, old.ServerURL, old.MachineID); where != "" {
					leaving += " in " + where
				}
			}
		}
	}
	if _, err := fmt.Fprintf(command.ErrOrStderr(), "Re-pairing: this computer leaves %s and joins the account or team of this pairing token.\n", leaving); err != nil {
		return err
	}
	if err := bootstrap.ClearReplacement(); err != nil {
		return fmt.Errorf("clear the old replacement note before re-pairing: %w", err)
	}
	// The old machine leaves with its own credential before the wipe (pb uninstall's self-removal), so the console does
	// not list it twice whatever account the new token belongs to, as a Tailscale re-auth replaces the node. Best effort.
	if err := installDependenciesOf(command.Context()).disconnectMachine(actionContext(command, nil)); err != nil {
		if _, err := fmt.Fprintf(command.ErrOrStderr(), "The old machine %s could not be removed from its account and may still be listed; remove it in the console (Machines, Remove) if so.\n", old.MachineID); err != nil {
			return err
		}
	}
	if err := installDependenciesOf(command.Context()).freshCleanup(command); err != nil {
		if !privilegedCleanupOnly(err) {
			return fmt.Errorf("the old machine left its account, but this computer's old setup could not be fully removed; run pb pair again: %w", err)
		}
		preserved, inboxErr := freshResetPreserved(command)
		if inboxErr != nil {
			return err
		}
		if purgeErr := installDependenciesOf(command.Context()).purgeUserState(command, preserved); purgeErr != nil {
			return errors.Join(err, purgeErr)
		}
		if _, err := fmt.Fprintln(command.ErrOrStderr(), leftSystemServiceLine(runtime.GOOS, "pb pair")); err != nil {
			return err
		}
	}
	return nil
}
