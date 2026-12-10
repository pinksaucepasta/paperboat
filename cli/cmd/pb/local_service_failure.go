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
// computer never set up (not added and not signed in) signs in, a signed-in one that was not added runs pb setup, an
// added one whose service does not answer starts it. Every other failure comes back unchanged, among them a stopped
// Windows service (its repair) and a service not installed on an added computer (its own message).
func explainNoLocalService(configPath string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	if noLocalService(err) || localDaemonStopped(err) {
		if refusal := workSocketRefusal(); refusal != nil {
			return refusal
		}
	}
	var preparation commandPreparationFailure
	if _, lookup := configuredMachineID(); errors.As(lookup, &preparation) && preparation.step == prepareMachineNotAdded {
		if !signedInWith(configPath) {
			return commandPreparationFailure{step: prepareMachineNotAdded, cause: err}
		}
		if !localDaemonStopped(err) && (errors.Is(err, localdaemon.ErrServiceNotInstalled) || noLocalService(err)) {
			return commandPreparationFailure{step: prepareSignedInNotAdded, cause: err}
		}
		return err
	}
	if errors.Is(err, localdaemon.ErrServiceNotInstalled) || localDaemonStopped(err) {
		return err
	}
	if noLocalService(err) {
		return commandPreparationFailure{step: prepareServiceStopped, cause: err}
	}
	return err
}

// noLocalService is a failure to reach the service: nothing listens, or its socket or endpoint file is not there.
func noLocalService(err error) bool {
	return errors.Is(err, localapi.ErrTransportUnavailable) || errors.Is(err, os.ErrNotExist)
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
	if !ok {
		return preparation, false
	}
	switch preparation.step {
	case prepareMachineNotAdded, prepareSignedInNotAdded, prepareServiceStopped, prepareInstallRunning:
		return preparation, true
	}
	return preparation, false
}
