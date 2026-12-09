package main

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

// doctorDependencies are the edges pb doctor reads that tests replace: the host service and machine guard live at
// fixed system paths, not under HOME.
type doctorDependencies struct {
	// hostd checks the native host supervisor.
	hostd func() []doctorpkg.Probe
	// sshSources checks the host's managed SSH setup: the machine guard's loopback addresses (macOS), the managed
	// sshd service (Windows).
	sshSources func() []doctorpkg.Probe
	// privilegedRepair is what --repair does before the checks: nothing on Linux and macOS, the elevated repair of a
	// paired installation on Windows.
	privilegedRepair func(context.Context) error
	// ownerStopped reports whether the owner stopped this machine with pb service stop.
	ownerStopped func(context.Context) bool
	// serviceInstalled asks the service manager, without starting anything, whether the local service is registered.
	serviceInstalled func(context.Context) (bool, error)
	// undoOwnerStop is what --repair does first on such a machine.
	undoOwnerStop func(context.Context) error
	// startStoppedDaemon starts an installed local service that is not running, as pb service start does. --repair
	// runs it when the local service does not answer: on Linux and macOS installService only checks the unit the
	// privileged install wrote and starts nothing; on Windows installService itself starts the service.
	startStoppedDaemon func(context.Context) error
	// guardStatus asks the running machine guard for its status (version and code revision).
	guardStatus func(context.Context) (machineguard.RuntimeStatus, error)
	// guardStartFailure is the reason the guard last stopped before serving.
	guardStartFailure func() string
	// guardNotExpected reports a computer that runs no machine guard by design (the foreground container mode).
	guardNotExpected func() bool
	// renewalRefused reads whether the daemon recorded that the server refused this machine's identity renewal (401).
	renewalRefused func() bool
	// machineRecord reads one machine's current record from the server.
	machineRecord func(context.Context, *cobra.Command, string) (api.UserMachine, error)
}

func defaultDoctorDependencies() doctorDependencies {
	return doctorDependencies{
		hostd:              doctorHostdProbes,
		sshSources:         doctorSSHSourceProbes,
		privilegedRepair:   platformDoctorRepair,
		ownerStopped:       daemoncmd.OwnerStopped,
		undoOwnerStop:      daemoncmd.UndoOwnerStop,
		startStoppedDaemon: platformDoctorStartDaemon,
		serviceInstalled:   localServiceInstalled,
		guardStatus:        readRunningMachineGuardStatus,
		guardStartFailure:  machineguard.StartFailure,
		guardNotExpected:   doctorGuardNotExpected,
		renewalRefused:     renewalRefusedInState,
		machineRecord:      doctorMachineRecord,
	}
}

func doctorDependenciesOf(ctx context.Context) doctorDependencies {
	return dependenciesIn(ctx, defaultDoctorDependencies)
}

func readRunningMachineGuardStatus(ctx context.Context) (machineguard.RuntimeStatus, error) {
	client, err := machineguard.Connect(ctx, machineguard.DefaultSocket)
	if err != nil {
		return machineguard.RuntimeStatus{}, err
	}
	defer client.Close()
	return client.Status(ctx)
}

func localServiceInstalled(ctx context.Context) (bool, error) {
	executable, err := os.Executable()
	if err != nil {
		return false, err
	}
	state, err := localdaemon.InspectSystemService(ctx, executable)
	return state.Installed, err
}

// doctorMachineRecord asks outside any workspace, as the daemon's machine list does: scoped to the selected one,
// the server answers 404 for a machine of another.
func doctorMachineRecord(ctx context.Context, command *cobra.Command, machineID string) (api.UserMachine, error) {
	commandContext := actionContext(command, []string{machineID})
	commandContext.Context = ctx
	d, err := buildDeps(commandContext)
	if err != nil {
		return api.UserMachine{}, err
	}
	credential, err := d.auth.Credential()
	if err != nil {
		return api.UserMachine{}, err
	}
	client := api.New(d.cfg.ServerURL, credential, nil)
	client.SetCredentialSource(d.auth)
	return client.GetUserMachine(ctx, machineID)
}

func renewalRefusedInState() bool {
	root := strings.TrimSpace(os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT"))
	if root == "" {
		var err error
		if root, err = helperconfig.DefaultStateRoot(os.Getenv); err != nil {
			return false
		}
	}
	return enrollment.RenewalRefused(root, time.Now().UTC())
}
