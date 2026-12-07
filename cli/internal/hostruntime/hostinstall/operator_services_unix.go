//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// The local daemon and config sync units are system units that run as the operator account, written by the
// same privileged step that writes hostd and the updater (as Tailscale's and NetBird's installers register their
// service). The account always comes from the root-owned install metadata, never from the caller.

var operatorServiceRunner service.Runner = service.ExecRunner{}

// operatorServiceDefinitions renders the daemon and config sync units for owner, the recorded operator.
func operatorServiceDefinitions(owner Request, paths installPaths, root string) ([]service.Config, error) {
	if owner.Platform != "linux" && owner.Platform != "darwin" || owner.User == "" || owner.Group == "" || owner.UID < 0 || (owner.UID == 0) != (owner.User == "root") || !isAbsClean(owner.Home) || !isAbsClean(paths.worker) ||
		// Only a computer not paired yet has no state root: its daemon derives the default one from HOME.
		owner.StateRoot == "" && !owner.EnrollmentPending || owner.StateRoot != "" && !isAbsClean(owner.StateRoot) {
		return nil, ErrInvalidRequest
	}
	daemonArguments := []string{"daemon"}
	if server := strings.TrimSpace(owner.ControlURL); server != "" {
		if strings.ContainsAny(server, "\x00\r\n\t ") || len(server) > 2048 {
			return nil, ErrInvalidRequest
		}
		daemonArguments = append(daemonArguments, "--server", server)
	}
	var daemonController, configController service.Controller
	if owner.Platform == "darwin" {
		daemonController = service.LaunchdController{Runner: operatorServiceRunner, UID: owner.UID, Label: service.DaemonLabel}
		configController = service.LaunchdController{Runner: operatorServiceRunner, UID: owner.UID, Label: service.ConfigLabel}
	} else {
		daemonController = service.SystemdController{Runner: operatorServiceRunner, Unit: "paperboatd.service", KeepDisabled: true}
		configController = service.SystemdController{Runner: operatorServiceRunner, Unit: service.ConfigUnit, KeepDisabled: true}
	}
	// The recorded state root (the config unit gets it as --state-root): pb daemon would otherwise derive one from HOME.
	environment := map[string]string{"HOME": owner.Home}
	configArguments := []string{"daemon", "__runtime-config"}
	if owner.StateRoot != "" {
		environment["PAPERBOAT_RUNTIME_STATE_ROOT"] = owner.StateRoot
		configArguments = append(configArguments, "--state-root", owner.StateRoot)
	}
	// Root writes these, and the operator reads its daemon's declaration (state namespace, server, readiness).
	readable := os.Geteuid() == 0
	return []service.Config{
		{Platform: owner.Platform, Kind: service.DaemonKind, ConfigRoot: root, Executable: paths.worker, AccountReadableDefinition: readable,
			User: owner.User, Group: owner.Group, Arguments: daemonArguments, Environment: environment, Controller: daemonController},
		{Platform: owner.Platform, Kind: service.ConfigKind, ConfigRoot: root, Executable: paths.worker, AccountReadableDefinition: readable,
			User: owner.User, Group: owner.Group, Arguments: configArguments,
			Environment: map[string]string{"HOME": owner.Home}, Controller: configController},
	}, nil
}

func isAbsClean(path string) bool {
	return len(path) <= 1024 && strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\x00\r\n") && filepath.Clean(path) == path
}

// loadOperator and loadRecordedOperator are replaced in tests (the real metadata must be root-owned).
var (
	loadOperator         = LoadEnrolledOwner
	loadRecordedOperator = func() (Request, error) { return loadRecordedInstall(platformPaths().metadata) }
)

// RecordedOperatorUID is the account the system install runs as, from its root-owned record (root only).
func RecordedOperatorUID() (int, error) {
	owner, err := loadRecordedOperator()
	return owner.UID, err
}

// operatorOwner loads the recorded operator. invokingUID is the uid the sudo helper named, which must be that
// operator (root included, for a root install); -1 means root ran the step directly, which may be any administrator.
func operatorOwner(invokingUID int) (Request, error) {
	if invokingUID < 0 {
		return loadRecordedOperator()
	}
	return loadOperator(invokingUID)
}

// InstallOperatorServices writes and (re)starts the local daemon and config sync units for the recorded
// operator. Called by the root install, commit and supplied-update steps after they succeed.
func InstallOperatorServices(ctx context.Context, invokingUID int) error {
	owner, err := operatorOwner(invokingUID)
	if err != nil {
		return err
	}
	return writeOperatorServices(ctx, owner, platformPaths(), "/")
}

// InstallSuppliedOperatorServices follows a successful supplied install or rollback of input, which SuppliedBinary
// verified to name the invoking account. A first install has no installation record until its commit, and an
// unpaired record may name an older server: the daemon unit then comes from the request. Rolling a first install
// back removes it.
func InstallSuppliedOperatorServices(ctx context.Context, input Request, operation string, invokingUID int) error {
	return installSuppliedOperatorServices(ctx, input, operation, invokingUID, platformPaths(), "/")
}

func installSuppliedOperatorServices(ctx context.Context, input Request, operation string, invokingUID int, paths installPaths, root string) error {
	recorded, err := operatorOwner(invokingUID)
	absent := installNotExistOnly(err)
	if err != nil && !absent {
		return err
	}
	switch {
	case operation == "install-supplied" && (absent || recorded.EnrollmentPending):
		return writeOperatorServices(ctx, unboundSuppliedRequest(input), paths, root)
	case absent:
		return removeOperatorServices(ctx, unboundSuppliedRequest(input), paths, root)
	default:
		return writeOperatorServices(ctx, recorded, paths, root)
	}
}

func writeOperatorServices(ctx context.Context, owner Request, paths installPaths, root string) error {
	definitions, err := operatorServiceDefinitions(owner, paths, root)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(owner.StateRoot, "machine-registration.json")); owner.EnrollmentPending || err != nil {
		// The config sync worker exits without a machine registration; install it only once there is one.
		definitions = definitions[:1]
	}
	for _, definition := range definitions {
		installer, err := service.New(definition)
		if err != nil {
			return err
		}
		// Replace restarts a running unit on the newly installed binary; its rollback is not kept: the
		// supplied-update rollback restores the binary and reruns this step.
		// A job the owner disabled keeps its new declaration and stays off; that is not a failed install.
		if _, err := installer.Replace(ctx); err != nil && !errors.Is(err, service.ErrServiceDisabled) {
			return err
		}
	}
	return nil
}

// removeOperatorServices removes both units for owner, a request the uninstall step has already validated.
func removeOperatorServices(ctx context.Context, owner Request, paths installPaths, root string) error {
	definitions, err := operatorServiceDefinitions(owner, paths, root)
	if err != nil {
		return err
	}
	var result error
	for _, definition := range definitions {
		result = errors.Join(result, service.Remove(ctx, definition))
	}
	return result
}
