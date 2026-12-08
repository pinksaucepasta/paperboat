package main

import (
	"context"
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// explainNoLocalService says why a command could not use this computer's Paperboat service and what to run next: a
// computer never set up (not added and not signed in) signs in, an added one whose service does not answer starts it.
// Every other failure, including a service that is not installed (its own message), comes back unchanged.
func explainNoLocalService(configPath string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var preparation commandPreparationFailure
	if _, lookup := configuredMachineID(); errors.As(lookup, &preparation) && preparation.step == prepareMachineNotAdded {
		if signedInWith(configPath) {
			return err
		}
		return commandPreparationFailure{step: prepareMachineNotAdded, cause: err}
	}
	if errors.Is(err, localdaemon.ErrServiceNotInstalled) || localDaemonStopped(err) {
		return err
	}
	if errors.Is(err, localapi.ErrTransportUnavailable) || errors.Is(err, os.ErrNotExist) {
		return commandPreparationFailure{step: prepareServiceStopped, cause: err}
	}
	return err
}

// signedInWith reports a saved sign-in for the configured server.
func signedInWith(configPath string) bool {
	cfg, err := config.Load(configPath)
	if err != nil {
		return false
	}
	store, err := readOnlyWorkspaceProfileStore(cfg)
	if err != nil {
		return false
	}
	_, err = store.Load(cfg.ServerURL)
	return err == nil
}

// localServiceAnswer is a preparation failure that is itself the whole answer: what is wrong and the next step.
func localServiceAnswer(err error) (commandPreparationFailure, bool) {
	preparation, ok := soleCommandOwner(err).(commandPreparationFailure)
	return preparation, ok && (preparation.step == prepareMachineNotAdded || preparation.step == prepareServiceStopped)
}
