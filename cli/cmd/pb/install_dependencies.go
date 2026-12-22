package main

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// installDependencies are the edges of install, setup, fresh enrollment, local access and the commands that start
// the local daemon or move files: what registers a service, installs the running binary, prepares the host,
// removes or replaces a machine record, asks the machine guard, and opens a transfer.
type installDependencies struct {
	// installService owns the one production boundary that registers the local daemon.
	installService     localDaemonServiceInstaller
	installExecutable  func(context.Context, string, installsource.Source, string) (string, error)
	runningSource      func() (string, installsource.Source, error)
	verifySetupSource  func() error
	setupBackend       func(*command.Context) (*api.Client, error)
	setupPrerequisites func(context.Context) (uint16, error) // Windows: OpenSSH, with an administrator prompt
	freshCleanup       func(*cobra.Command) error
	purgeUserState     func(*cobra.Command, []string) error
	rememberReplaced   func() (string, error)
	replaceMachine     func(*command.Context, string, string) error
	freshExecutable    func() (string, error)
	transferClient     func(context.Context, *resolver.FileTransferTarget, api.UserMachine, string) (*filetransfer.NativeClient, io.Closer, error)
	guardStatus        func(context.Context) (machineguard.RuntimeStatus, error) // the only owner of the local access domain
	applyLocalAccess   func(context.Context, *config.Config, string) error
	disconnectMachine  func(*command.Context) error
	agentSkill         func(ctx context.Context, executable string) []string // the folders that hold pb's skill for AI agents
	serverAnswers      func(context.Context, string) error
	awaitingEnrollment func(context.Context) bool // the local daemon says this computer is signed out or not added
	inheritedServer    func() (string, bool)      // saved or installed server a plain pb install keeps (known=false: cannot tell)
}

func defaultInstallDependencies() installDependencies {
	return installDependencies{
		installService:     installCurrentUserService,
		installExecutable:  hostruntimecmd.InstallRunningBinary,
		agentSkill:         installedAgentSkill,
		runningSource:      installsource.Current,
		verifySetupSource:  hostruntimecmd.VerifyInstallSource,
		setupBackend:       backendClient,
		setupPrerequisites: setupPlatformHostPrerequisites,
		freshCleanup:       runFreshEnrollmentCleanup,
		purgeUserState:     purgeUserPaperboatState,
		rememberReplaced:   rememberReplacedMachine,
		replaceMachine:     replaceUserMachine,
		freshExecutable:    existingFreshEnrollmentExecutable,
		transferClient:     openTransferCommandClient,
		guardStatus:        machineGuardStatus,
		applyLocalAccess:   applyLocalAccessConfig,
		disconnectMachine:  disconnectOwnMachine,
		serverAnswers:      serverAnswersAsAPI,
		awaitingEnrollment: localDaemonAwaitingEnrollment,
		inheritedServer:    inheritedInstallServer,
	}
}

func installDependenciesOf(ctx context.Context) installDependencies {
	return dependenciesIn(ctx, defaultInstallDependencies)
}

// installCurrentUserService checks that paperboatd is installed: the privileged install step owns the unit and
// paperboatd starts the host. A command test injects its own installer, so a test binary never reads this
// computer's real installation.
func installCurrentUserService(context.Context, string, string, string) error {
	if testing.Testing() {
		return errors.New("local daemon installation is disabled during command tests")
	}
	return requireInstalled()
}

// inheritedInstallServer reads this computer's saved or installed server; a command test never reads the
// test account's real configuration and injects its own answer where it needs one.
func inheritedInstallServer() (string, bool) {
	if testing.Testing() {
		return "", false
	}
	return hostruntimecmd.InheritedInstallServer()
}
