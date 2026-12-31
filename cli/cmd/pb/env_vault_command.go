package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/spf13/cobra"
)

func defaultPasswordVault(command *cobra.Command) (environmentmanager.PasswordVault, error) {
	client, store, profile, err := e2eeClient(actionContext(command, nil))
	if err != nil {
		return environmentmanager.PasswordVault{}, err
	}
	if store.Secrets, err = vaultCustody(command, profile); err != nil {
		return environmentmanager.PasswordVault{}, err
	}
	if err := store.RequireEnvironmentSecureStore(); err != nil {
		return environmentmanager.PasswordVault{}, err
	}
	return environmentmanager.PasswordVault{WorkspaceID: client.Workspace(), Client: client, Store: store, Issuer: profile.Issuer, AccountID: profile.Account.ID}, nil
}

// vaultCustody is where this computer keeps the opened vault: its keychain, or the daemon's memory where it has none.
func vaultCustody(command *cobra.Command, profile config.Profile) (config.SecretStore, error) {
	if config.CredentialStoreAvailable() {
		return config.KeyringStore{}, nil
	}
	return newDaemonVaultCustody(command, profile)
}

// lockVaultAtSignOut locks the variables of the account that signs out, as the console does.
func lockVaultAtSignOut(ctx context.Context, issuer string, store config.ProfileStore) error {
	profile, err := store.Load(issuer)
	if err != nil {
		return nil // nobody is signed in
	}
	command := &cobra.Command{Use: "lock"}
	command.SetContext(ctx)
	if store.Secrets, err = vaultCustody(command, profile); err != nil {
		return err
	}
	err = store.LockPasswordVault(profile.Issuer, profile.Account.ID)
	// No vault here, or no daemon that could hold its keys.
	if errors.Is(err, config.ErrSecretNotFound) || errors.Is(err, environmentmanager.ErrVaultLocked) || errors.Is(err, localapi.ErrTransportUnavailable) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	return err
}

func defaultPasswordPrompt(command *cobra.Command, title string) ([]byte, error) {
	input, ok := command.InOrStdin().(*os.File)
	if !ok || !environmentVariableTerminal(command) {
		return nil, localArgumentError("the password needs an interactive terminal; in a script use --password-stdin or --password-file")
	}
	return prompt.Secret(prompt.SecretOptions{Context: command.Context(), Title: title, Stdin: input, Output: command.ErrOrStderr(), MaxBytes: 1024})
}

// vaultActionDone is what each command says once it worked.
var vaultActionDone = map[string]string{
	"init":     "Variables are set up and unlocked on this machine. Add one with pb env set <name>.",
	"unlock":   "Your variables are unlocked on this machine.",
	"password": "Password changed.",
	"lock":     "Your variables are locked on this machine.",
	"resume":   "Nothing is left unfinished.",
	"recovery": "Recovery code updated.",
	"recover":  "Password and recovery code replaced; your variables are unlocked on this machine.",
}

func addPasswordVaultCommands(root *cobra.Command) {
	for _, action := range []string{"init", "unlock", "password", "lock", "resume", "recovery", "recover"} {
		cmd := &cobra.Command{Use: action, Args: commandArgs(cobra.NoArgs)}
		switch action {
		case "init":
			cmd.Short = "Set up variables: choose the password that encrypts them"
		case "unlock":
			cmd.Short = "Unlock your variables on this machine"
		case "password":
			cmd.Short = "Change the password that unlocks your variables"
		case "lock":
			cmd.Short = "Lock your variables on this machine"
		case "recovery":
			cmd.Short = "Create, replace or turn off the recovery code"
		case "recover":
			cmd.Short = "Forgot the password: use the recovery code to set a new one"
		case "resume":
			cmd.Short = "Finish a change that was interrupted"
		}

		if action == "init" || action == "recovery" || action == "recover" {
			cmd.Flags().String("recovery-file", "", "save a newly generated recovery code to a new absolute file path")
		}
		if action == "recovery" {
			cmd.Flags().Bool("disable", false, "disable recovery-code access to the current vault")
		}
		if action == "recover" {
			cmd.Flags().String("recovery-input-file", "", "read the old recovery code from an absolute owner-only file")
		}
		if action == "init" || action == "unlock" || action == "password" || action == "recover" {
			addVaultPasswordFlags(cmd)
		}
		addVaultJSONFlag(cmd)
		cmd.RunE = func(command *cobra.Command, _ []string) error {
			recoverySaved := false
			var password, oldCode []byte
			var err error
			if action == "init" || action == "unlock" || action == "password" {
				password, err = vaultPasswordForOperation(command, "Environment password", action != "unlock")
				if err != nil {
					return err
				}
				defer clear(password)
			}
			if action == "recover" {
				path, pathErr := command.Flags().GetString("recovery-file")
				if pathErr != nil {
					return safeCommandFailureFor("could not read the recovery output option", pathErr)
				}
				if strings.TrimSpace(path) == "" {
					return localArgumentError("recovery requires --recovery-file for the replacement code")
				}
				oldCode, err = readVaultRecoveryInput(command)
				if err != nil {
					return err
				}
				defer clear(oldCode)
				password, err = vaultPasswordForOperation(command, "New environment password", true)
				if err != nil {
					return err
				}
				defer clear(password)
			}
			if action == "recovery" {
				disabled, flagErr := command.Flags().GetBool("disable")
				path, pathErr := command.Flags().GetString("recovery-file")
				if flagErr != nil || pathErr != nil {
					return safeCommandFailureFor("could not read the recovery options", errors.Join(flagErr, pathErr))
				}
				if disabled && strings.TrimSpace(path) != "" || !disabled && strings.TrimSpace(path) == "" {
					return localArgumentError("choose --disable or --recovery-file")
				}
			}
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if err != nil {
				return err
			}
			switch action {
			case "lock":
				err = manager.Store.LockPasswordVault(manager.Issuer, manager.AccountID)
			case "resume":
				err = manager.Resume(command.Context())
				if environmentFailureHasMarker(err, func(cause error) bool {
					switch cause.(type) {
					case *environmentmanager.ScopeRefreshConflict, *environmentmanager.ScopePublicationPending:
						return true
					}
					return false
				}) {
					err = safeEnvironmentVariableCommandError(command.Context(), err)
				}
				if onlyEnvironmentLayerRefreshConflict(err) {
					err = nil
				}
				if environmentFailureHasMarker(err, func(cause error) bool {
					_, ok := cause.(*environmentmanager.LayerPublicationPending)
					return ok
				}) {
					err = &envHostRefreshFailure{cause: err, publicationPending: true}
				}
			case "recovery":
				disabled, _ := command.Flags().GetBool("disable")
				path, _ := command.Flags().GetString("recovery-file")
				var code []byte
				if !disabled {
					code, err = saveNewVaultRecoveryCode(path)
					if err != nil {
						return err
					}
					defer clear(code)
					recoverySaved = true
				}
				err = manager.ReplaceRecovery(command.Context(), code)
			case "recover":
				path, _ := command.Flags().GetString("recovery-file")
				replacement, saveErr := saveNewVaultRecoveryCode(path)
				if saveErr != nil {
					return saveErr
				}
				defer clear(replacement)
				recoverySaved = true
				err = manager.Recover(command.Context(), oldCode, password, replacement)
			default:
				switch action {
				case "init":
					path, _ := command.Flags().GetString("recovery-file")
					var code []byte
					if path != "" {
						code, err = saveNewVaultRecoveryCode(path)
						if err != nil {
							return err
						}
						defer clear(code)
						recoverySaved = true
					}
					err = manager.InitializeWithRecovery(command.Context(), password, code)
					if errors.Is(err, environmentmanager.ErrVaultExists) {
						if recoverySaved { // its code opens nothing
							err = errors.Join(err, os.Remove(path))
						}
						return envCommandError(err, "This account's variables are set up already; nothing was changed. Open them here with `pb env unlock`, or with `pb env recover` if you forgot the password.")
					}
				case "unlock":
					err = manager.Unlock(command.Context(), password)
				case "password":
					err = manager.ChangePassword(command.Context(), password)
				}
			}
			if message := vaultPasskeyRefusal(err); message != "" {
				if recoverySaved { // nothing was changed, so its code opens nothing
					path, _ := command.Flags().GetString("recovery-file")
					err = errors.Join(err, os.Remove(path))
				}
				return envCommandError(err, message)
			}
			if err != nil {
				if recoverySaved {
					return fmt.Errorf("%w; retain the new recovery file: activation is unconfirmed; run `pb env resume` to reconcile any pending publication before retrying", err)
				}
				return vaultCredentialCommandError(err)
			}
			// Not after init: a new vault has no scopes to deliver, and the server names only grants made to its own key.
			if action == "unlock" || action == "resume" || action == "recover" {
				if err := refreshENVLayers(command, manager, false); err != nil {
					return err
				}
			}
			fields := map[string]any{}
			switch action {
			case "lock":
				fields["locked"] = true
			case "resume":
				fields["reconciled"] = true
			case "recovery":
				disabled, _ := command.Flags().GetBool("disable")
				path, _ := command.Flags().GetString("recovery-file")
				fields["recovery_enabled"] = !disabled
				if !disabled {
					fields["recovery_file"] = path
				}
			case "recover":
				path, _ := command.Flags().GetString("recovery-file")
				fields["recovery_file"] = path
				fields["recovered"] = true
			default:
				switch action {
				case "init":
					fields["initialized"] = true
					path, _ := command.Flags().GetString("recovery-file")
					if strings.TrimSpace(path) != "" {
						fields["recovery_file"] = path
					}
				case "unlock":
					fields["unlocked"] = true
				case "password":
					fields["password_updated"] = true
				}
			}
			return writeVaultResult(command, action, vaultActionDone[action], fields)
		}
		root.AddCommand(cmd)
	}
	remove := &cobra.Command{
		Use:   "remove",
		Short: "Forget your variables' keys on this machine",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			return runPasswordVaultRemove(command)
		},
	}
	addYesFlag(remove)
	addVaultJSONFlag(remove)
	root.AddCommand(remove)
	reset := &cobra.Command{
		Use:   "reset",
		Short: "Lost password and recovery code: delete your variables and start over",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			return runPasswordVaultReset(command)
		},
	}
	addYesFlag(reset)
	reset.Flags().String("recovery-file", "", "save a newly generated recovery code to a new absolute file path")
	addVaultPasswordFlags(reset)
	addVaultJSONFlag(reset)
	root.AddCommand(reset)
}

func runPasswordVaultReset(command *cobra.Command) error {
	passwordPath, passwordStdin, err := vaultPasswordSource(command)
	if err != nil {
		return err
	}
	if jsonOutputRequested(command) && passwordPath == "" && !passwordStdin {
		return localArgumentError("--json requires --password-file or --password-stdin")
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	if err := confirmPermanent(command, "Delete your variables and passkeys and start over?", accountEmail(command, manager.AccountID)); err != nil {
		return err
	}
	password, explicit, err := readVaultPasswordSource(command)
	if err != nil {
		return err
	}
	if explicit {
		if len(password) == 0 {
			clear(password)
			return localArgumentError("the environment password cannot be empty")
		}
		defer clear(password)
	} else {
		password, err = confirmedVaultPassword(command)
		if err != nil {
			return err
		}
		defer clear(password)
	}
	recoveryPath, _ := command.Flags().GetString("recovery-file")
	var recovery []byte
	recoverySaved := false
	if recoveryPath != "" {
		recovery, err = saveNewVaultRecoveryCode(recoveryPath)
		if err != nil {
			return err
		}
		defer clear(recovery)
		recoverySaved = true
	}
	err = manager.ResetPersonal(command.Context(), password, recovery, true)
	if err != nil {
		if recoverySaved {
			return fmt.Errorf("%w; retain the new recovery file: activation is unconfirmed; run `pb env resume` to reconcile any pending publication before retrying", err)
		}
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	fields := map[string]any{"reset": true}
	if recoveryPath != "" {
		fields["recovery_file"] = recoveryPath
	}
	return writeVaultResult(command, "reset", "Your old variables are deleted. The new password is set.", fields)
}

func runPasswordVaultRemove(command *cobra.Command) error {
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	if err := confirmMutation(command, "", "Forget the keys to your variables on this machine? `pb env unlock` brings them back."); err != nil {
		return err
	}
	if err := manager.Store.RemovePasswordVault(manager.Issuer, manager.AccountID); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	return writeVaultResult(command, "remove", "This machine no longer holds the keys to your variables. The variables themselves were not changed; pb env unlock brings the keys back.", map[string]any{"removed": true, "remote_unchanged": true})
}

// accountEmail is what a person types to confirm deleting their own variables.
func accountEmail(command *cobra.Command, accountID string) func() (string, error) {
	return func() (string, error) {
		client, err := backendForCommand(command)
		if err != nil {
			return "", err
		}
		me, err := client.Me(command.Context())
		return firstNonEmpty(me.Email, accountID), err
	}
}

func saveNewVaultRecoveryCode(path string) ([]byte, error) {
	code, err := environmente2ee.GenerateVaultRecoveryCode()
	if err != nil {
		return nil, err
	}
	if err := writeEnvironmentRecoveryFile(path, code); err != nil {
		clear(code)
		return nil, err
	}
	return code, nil
}
func confirmedVaultPassword(command *cobra.Command) ([]byte, error) {
	return vaultPasswordForOperation(command, "New environment password", true)
}

// vaultPasskeyRefusal says why a new password was refused for a passkey that opens the vault in the console, or "".
func vaultPasskeyRefusal(err error) string {
	if unverified := (*environmente2ee.VaultPasskeyError)(nil); errors.As(err, &unverified) {
		return fmt.Sprintf("Your passkey %q could not be verified, so the password was not changed. Remove it in the console under Environment, Settings, then run the command again.", unverified.Name)
	}
	if errors.Is(err, environmentmanager.ErrVaultPasskeysChanged) {
		return "A passkey was added to your vault meanwhile, so the password was not changed. Run the command again."
	}
	return ""
}

// vaultCredentialCommandError names a wrong password or recovery code; the
// vault deliberately does not say which check failed.
func vaultCredentialCommandError(err error) error {
	if onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmente2ee.ErrVaultUnlock) }) {
		return envCommandError(err, "That password or recovery code does not unlock this account's variables; nothing was changed. Retry with the right one, or run `pb env recover` with your recovery code.")
	}
	return err
}
