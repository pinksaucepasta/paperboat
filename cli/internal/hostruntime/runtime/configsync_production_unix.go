//go:build darwin || linux || windows

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

type productionConfigSyncConfig struct {
	ControlURL      string
	ControlHost     string
	RepositoryHosts []string
	HomeRoot        string
	StateRoot       string
	Identities      configsync.TokenSource
	Proofs          configsync.ProofSource
	OperationID     configsync.OperationIDSource
	Transport       http.RoundTripper
	// Events, when set, wakes the engine on the config topic; it starts with the first runtime.
	Events *machineevents.Hub
}

type ProductionConfigWorkerConfig struct {
	ControlURL      string
	StateRoot       string
	HomeRoot        string
	RepositoryHosts []string
	Transport       http.RoundTripper
}

// resolvedDirectory names a directory without links, as config sync requires of its roots: macOS root's home is
// below the /var link. Both roots are resolved, so the state root stays excluded from a home that holds it.
func resolvedDirectory(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func RunProductionConfigWorker(ctx context.Context, config ProductionConfigWorkerConfig) error {
	controlURL, err := url.Parse(strings.TrimSpace(config.ControlURL))
	if err != nil || controlURL.Scheme != "https" || controlURL.Hostname() == "" || !filepath.IsAbs(config.StateRoot) || !filepath.IsAbs(config.HomeRoot) {
		return ErrProductionInvalid
	}
	config.HomeRoot, config.StateRoot = resolvedDirectory(config.HomeRoot), resolvedDirectory(config.StateRoot)
	identities, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: controlURL.String(), StateRoot: config.StateRoot, Transport: config.Transport})
	if err != nil {
		return err
	}
	eventsTransport := config.Transport
	if eventsTransport == nil {
		eventsTransport = httptransport.Default() // the control client's default too
	}
	events, err := machineevents.New(machineevents.Config{ControlURL: controlURL.String(), Tokens: identities, Proofs: identities, OperationID: randomProductionOperationID, Transport: eventsTransport})
	if err != nil {
		return err
	}
	service, err := newProductionConfigSync(productionConfigSyncConfig{
		ControlURL: controlURL.String(), ControlHost: controlURL.Hostname(), RepositoryHosts: config.RepositoryHosts,
		HomeRoot: config.HomeRoot, StateRoot: config.StateRoot,
		Identities: identities, Proofs: identities, OperationID: randomProductionOperationID, Transport: config.Transport,
		Events: events,
	})
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = events.Shutdown(shutdownCtx)
	}()
	if err := service.Start(ctx); err != nil {
		return err
	}
	// Start owns an asynchronous component. The standalone worker owns the
	// process lifetime and must join it before the service process exits.
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return service.Shutdown(shutdownCtx)
}

func randomProductionOperationID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "operation_" + id.String(), nil
}

func newProductionConfigSync(config productionConfigSyncConfig) (*configsync.Supervisor, error) {
	client, err := configsync.NewControlClient(configsync.ControlClientConfig{
		BaseURL: config.ControlURL, AllowedHosts: []string{config.ControlHost},
		RepositoryHosts: config.RepositoryHosts, Identities: config.Identities,
		Proofs: config.Proofs, OperationID: config.OperationID, Transport: config.Transport,
	})
	if err != nil {
		return nil, err
	}
	machinePath, err := configsync.DefaultMachineSourcePath()
	if err != nil {
		return nil, err
	}
	loadMachine := func() (configsync.SourceConfig, error) {
		return configsync.LoadSourceConfig(machinePath, configsync.DefaultSourceConfigLimits())
	}
	// The hub starts with the first runtime, or the first time the server says the machine has no assignment (or its
	// repository is gone): the supervisor then waits for the config topic, which the server moves when an assignment
	// is created, changed or consented to, instead of asking for a credential every 30 s. One held wait (~55 s) per
	// such machine replaces two refused credential requests a minute.
	// The supervisor and the engine each hold their own subscription: a subscription's wake is one buffered token, and
	// with one shared channel whichever read first took it from the other (an engine holding a gone repository could
	// eat the wake meant for the supervisor's restart onto the new assignment).
	var wake, engineWake <-chan struct{}
	var wakeHealthy func() bool
	var startEvents sync.Once
	startWake := func(ctx context.Context) (err error) {
		startEvents.Do(func() { err = config.Events.Start(ctx) })
		return err
	}
	if config.Events != nil {
		wake = config.Events.Subscribe(machineevents.TopicConfig).Changed()
		engineWake = config.Events.Subscribe(machineevents.TopicConfig).Changed()
		wakeHealthy = config.Events.Healthy
	} else {
		startWake = nil
	}
	return configsync.NewSupervisor(configsync.SupervisorConfig{
		Credentials: client, Wake: wake, StartWake: startWake, WakeHealthy: wakeHealthy,
		ConfigRevision: func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			source, err := loadMachine()
			if err != nil {
				return "", err
			}
			data, err := json.Marshal(source)
			if err != nil {
				return "", err
			}
			hash := sha256.Sum256(data)
			return hex.EncodeToString(hash[:]), nil
		},
		Factory: func(ctx context.Context, credential configsync.Credential) (configsync.Runtime, error) {
			machineSource, err := loadMachine()
			if err != nil {
				return nil, err
			}
			descriptor, err := client.RuntimeDescriptor(ctx)
			if err != nil {
				return nil, err
			}
			if descriptor.AssignmentID != credential.AssignmentID ||
				descriptor.EnvironmentID != credential.EnvironmentID ||
				descriptor.MachineID != credential.MachineID ||
				descriptor.WarningRevision != credential.WarningRevision {
				return nil, configsync.ErrAuthorization
			}
			descriptor.Policy.AbsoluteRuntimeExclusionRoots = append(descriptor.Policy.AbsoluteRuntimeExclusionRoots, machinePath)
			descriptor, err = protectConfigSyncRuntimeState(descriptor, config.HomeRoot, config.StateRoot)
			if err != nil {
				return nil, err
			}
			hash := sha256.Sum256([]byte(descriptor.AssignmentID))
			assignmentRoot := filepath.Join(config.StateRoot, "config-sync", hex.EncodeToString(hash[:16]))
			if err := os.MkdirAll(assignmentRoot, 0o700); err != nil {
				return nil, err
			}
			if err := repairConfigSyncStateAccess(filepath.Join(config.StateRoot, "config-sync")); err != nil {
				return nil, err
			}
			if err := pruneOrphanedAssignmentState(filepath.Join(config.StateRoot, "config-sync"), assignmentRoot); err != nil {
				return nil, err
			}
			assignmentRoot, err = filepath.EvalSymlinks(assignmentRoot)
			if err != nil {
				return nil, err
			}
			credentialRoot := filepath.Join(config.StateRoot, "config-sync", "repository-credentials")
			if err := configsync.EnsureRepositoryCredentialRoot(credentialRoot); err != nil {
				return nil, err
			}
			repository, reconciler, err := productionConfigRepository(config.HomeRoot, assignmentRoot, credentialRoot, descriptor, machineSource, client)
			if err != nil {
				return nil, err
			}
			publisher, err := configsync.NewPublisher(configsync.PublisherConfig{
				Authority: client, Repository: repository, AutomaticUpdates: descriptor.AutomaticUpdates,
				ApprovedRevision: descriptor.ApprovedPullRevision, RequireReview: descriptor.PullRepositoryID != "",
			})
			if err != nil {
				return nil, err
			}
			if startWake != nil {
				if err := startWake(ctx); err != nil {
					return nil, err
				}
			}
			// A wake from before this runtime is stale: Start syncs at once anyway.
			select {
			case <-engineWake:
			default:
			}
			return configsync.NewEngine(configsync.EngineConfig{
				HomeRoot: config.HomeRoot, Descriptor: descriptor, Syncer: publisher, Statuses: client,
				Diagnostics: reconciler, Manifest: reconciler,
				StatusPath: filepath.Join(assignmentRoot, "status.json"), Wake: engineWake,
			})
		},
	})
}

type productionConfigReconciler interface {
	configsync.DiagnosticsSource
	configsync.ManifestSource
}

func productionConfigRepository(homeRoot, assignmentRoot, credentialRoot string, descriptor configsync.RuntimeDescriptor, machineSource configsync.SourceConfig, client *configsync.ControlClient) (configsync.Repository, productionConfigReconciler, error) {
	if descriptor.PullRepositoryID == "" && descriptor.PushRepositoryID == "" {
		if descriptor.Mode != configsync.ModePushOnly {
			descriptor.PullRepositoryID = descriptor.RepositoryID
		}
		if descriptor.Mode != configsync.ModePullOnly {
			descriptor.PushRepositoryID = descriptor.RepositoryID
		}
	}
	primaryDirection := "pull"
	if descriptor.PullRepositoryID == "" {
		primaryDirection = "push"
	}
	sharedSource := func(ctx context.Context) (configsync.SourceConfig, error) {
		access, err := (configsync.DirectionalRepositoryAccess{Client: client, Direction: primaryDirection}).RepositoryAccess(ctx)
		if err != nil {
			return configsync.SourceConfig{}, err
		}
		source, _, err := configsync.ReadSharedAuthorizedRepositoryConfig(ctx, filepath.Join(assignmentRoot, "source-read"), credentialRoot, access, configsync.DefaultSourceConfigLimits())
		return source, err
	}
	makeRepository := func(name, repositoryID string, mode configsync.AssignmentMode, direction string, merge bool, pushBaselinePath, pullBaselinePath string) (*configsync.GitRepository, *configsync.PlaintextWorkspaceReconciler, error) {
		stateRoot := filepath.Join(assignmentRoot, name)
		if err := os.MkdirAll(stateRoot, 0o700); err != nil {
			return nil, nil, err
		}
		child := descriptor
		child.RepositoryID, child.Mode = repositoryID, mode
		reconciler, err := configsync.NewPlaintextWorkspaceReconciler(configsync.WorkspaceReconcilerConfig{HomeRoot: homeRoot, StateRoot: stateRoot, ComparisonStatusPath: filepath.Join(assignmentRoot, "status.json"), Descriptor: child, MachineSource: machineSource, ApprovedConfiguration: &descriptor, SharedSource: sharedSource, Resolutions: client, MergeConcurrentEdits: merge, PushBaselinePath: pushBaselinePath, PullBaselinePath: pullBaselinePath})
		if err != nil {
			return nil, nil, err
		}
		repository, err := configsync.NewGitRepository(configsync.GitRepositoryConfig{Root: filepath.Join(stateRoot, "repository"), CredentialRoot: credentialRoot, Access: configsync.DirectionalRepositoryAccess{Client: client, Direction: direction}, Reconciler: reconciler, PushTarget: direction == "push"})
		return repository, reconciler, err
	}
	if descriptor.Mode == configsync.ModePullOnly {
		return makeRepository("pull", descriptor.PullRepositoryID, configsync.ModePullOnly, "pull", false, "", "")
	}
	if descriptor.Mode == configsync.ModePushOnly {
		return makeRepository("push", descriptor.PushRepositoryID, configsync.ModePushOnly, "push", false, "", "")
	}
	pull, pullReconciler, err := makeRepository("pull", descriptor.PullRepositoryID, configsync.ModePullOnly, "pull", false, filepath.Join(assignmentRoot, "push", "baseline.json"), "")
	if err != nil {
		return nil, nil, err
	}
	push, pushReconciler, err := makeRepository("push", descriptor.PushRepositoryID, configsync.ModePushOnly, "push", true, "", filepath.Join(assignmentRoot, "pull", "baseline.json"))
	if err != nil {
		return nil, nil, err
	}
	return &configsync.SplitRepository{Pull: pull, Push: push}, combinedConfigDiagnostics{pullReconciler, pushReconciler}, nil
}

type combinedConfigDiagnostics struct {
	pull, push *configsync.PlaintextWorkspaceReconciler
}

func (d combinedConfigDiagnostics) Diagnostics() configsync.ReconciliationDiagnostics {
	return configsync.CombineDirectionalDiagnostics(d.pull.Diagnostics(), d.push.Diagnostics())
}
func (d combinedConfigDiagnostics) CurrentManifest() configsync.Manifest {
	return d.pull.CurrentManifest()
}

func (d combinedConfigDiagnostics) ObservedLocalFile(name string) (configsync.FileState, bool) {
	if state, known := d.push.ObservedLocalFile(name); known {
		return state, true
	}
	return d.pull.ObservedLocalFile(name)
}

func protectConfigSyncRuntimeState(
	descriptor configsync.RuntimeDescriptor,
	homeRoot string,
	stateRoot string,
) (configsync.RuntimeDescriptor, error) {
	descriptor.Policy.AbsoluteRuntimeExclusionRoots = append(descriptor.Policy.AbsoluteRuntimeExclusionRoots, filepath.Clean(stateRoot))
	relative, err := filepath.Rel(homeRoot, stateRoot)
	if err != nil {
		return configsync.RuntimeDescriptor{}, errors.Join(ErrProductionInvalid, err)
	}
	if relative == "." {
		return configsync.RuntimeDescriptor{}, errors.Join(ErrProductionInvalid, errors.New("config sync state root cannot be the managed home"))
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return descriptor, nil
	}
	relative = filepath.ToSlash(relative)
	for _, existing := range descriptor.Policy.RuntimeExclusionRoots {
		if existing == relative {
			return descriptor, nil
		}
	}
	descriptor.Policy.RuntimeExclusionRoots = append(descriptor.Policy.RuntimeExclusionRoots, relative)
	return descriptor, nil
}

// assignmentStateName matches a per-assignment state directory (16 bytes of the assignment id's hash).
var assignmentStateName = lazyre.New(`^[0-9a-f]{32}$`)

// pruneOrphanedAssignmentState removes the sync state of assignments this machine no longer has: an
// assignment keeps its id across configuration changes, so any other directory is left over from a
// removed or replaced assignment and would only hold a stale baseline.
func pruneOrphanedAssignmentState(root, keep string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if !entry.IsDir() || path == keep || !assignmentStateName.MatchString(entry.Name()) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}
