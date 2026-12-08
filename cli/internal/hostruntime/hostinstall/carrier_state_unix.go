//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/candidateoutput"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// unixCarrierInstallation belongs to the host installation lifecycle journal.
// Content pins retain the exact binary baseline without embedding an executable
// in the bounded journal. Capabilities and the ownership lock never rotate.
type unixCarrierInstallation struct {
	request     Request
	paths       installPaths
	carrierOnly bool
}
type unixCarrierBaseline struct {
	CarrierOnly bool                  `json:"carrier_only"`
	Carrier     *CarrierConfig        `json:"carrier,omitempty"`
	Metadata    []byte                `json:"metadata,omitempty"`
	Worker      *installsource.Source `json:"worker,omitempty"`
	// Candidate is the source being installed. The journal outlives the request that made it: a recovery starts
	// from the installed record, so the candidate's carrier, hostd and executable are named here, never derived.
	Candidate installsource.Source `json:"candidate"`
}

func deriveUnixCarrierConfig(r Request, paths installPaths) (CarrierConfig, error) {
	generation, err := sourceGeneration(r.Source)
	if err != nil {
		return CarrierConfig{}, err
	}
	root := filepath.Dir(carrierConfigPath(paths.instance))
	c := CarrierConfig{Schema: carrierSchema, Instance: paths.instance, Source: r.Source, Generation: generation,
		Executable: filepath.Join(filepath.Dir(paths.workerRollback), "pins", r.Source.SHA256, "pb"), UID: r.UID, GID: r.GID, User: r.User, Group: r.Group, RuntimeRoot: r.StateRoot,
		Environment: workerEnvironment(r), WorkerAddress: r.HelperListenAddress, HostdEndpoint: paths.hostdSocket, ControlEndpoint: carrierControlEndpoint(paths.hostdSocket, generation), HostdTokenFile: paths.hostdToken,
		DispatchCapabilityFile: filepath.Join(root, "dispatch.cap"), LockPath: filepath.Join(root, "owner-"+generation+".lock")}
	return c, c.Validate()
}

func (s unixCarrierInstallation) Capture(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	baseline := unixCarrierBaseline{CarrierOnly: s.carrierOnly, Candidate: s.request.Source}
	carrier, err := readCarrierConfigFile(ctx, s.paths.instance)
	if err == nil {
		if err = carrier.Source.Verify(carrier.Executable); err != nil {
			return nil, err
		}
		baseline.Carrier = &carrier
	} else if !installNotExistOnly(err) {
		return nil, err
	}
	previous, err := newInstallJournal(s.paths, s.request.Source)
	if err != nil {
		return nil, err
	}
	baseline.Metadata = previous.PreviousMetadata
	if previous.HadWorker {
		source := s.request.Source
		if len(baseline.Metadata) > 0 {
			installed, err := loadInstallMetadata(s.paths.metadata, s.request.UID)
			if err != nil {
				return nil, err
			}
			source = installed.Source
		}
		if err := source.Verify(s.paths.worker); err != nil {
			return nil, err
		}
		pin := filepath.Join(filepath.Dir(s.paths.workerRollback), "pins", source.SHA256, "pb")
		if _, err := os.Lstat(pin); installNotExistOnly(err) {
			if err := stageBinary(s.paths.worker, pin, source); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		if err := source.Verify(pin); err != nil {
			return nil, err
		}
		baseline.Worker = &source
	}
	return json.Marshal(baseline)
}

// restoreBaselineCarrier brings the previous generation back as the serving one. Its descriptor names it active before
// its process starts: a carrier started while the failed candidate is still the active generation waits as a standby
// for a network handover that never comes, and the machine stays offline (a test VM rollback injection, 31 s exec failures
// for minutes after "previous version restored").
func restoreBaselineCarrier(ctx context.Context, baseline CarrierConfig, publish func(CarrierConfig) error, start func(context.Context, CarrierConfig) error) error {
	if err := publish(baseline); err != nil {
		return err
	}
	return start(ctx, baseline)
}

// restoreAfterCandidate removes the failed candidate and brings the previous carrier back. A candidate that cannot be
// removed must not leave the baseline unrestored: the baseline is restored regardless and both failures are reported
// (removeErr is returned separately so the caller reports it whatever the restore did).
func restoreAfterCandidate(ctx context.Context, candidate CarrierConfig, baseline *CarrierConfig, remove func(context.Context, CarrierConfig) error, verify func(CarrierConfig) error, publish func(CarrierConfig) error, start func(context.Context, CarrierConfig) error) (removeErr, err error) {
	removeErr = remove(ctx, candidate)
	// A failed network handover may have released the previous carrier's network and exited it.
	if baseline == nil {
		return removeErr, nil
	}
	if baseline.Validate() != nil {
		return removeErr, ErrInvalidRequest
	}
	if err := verify(*baseline); err != nil {
		return removeErr, err
	}
	return removeErr, restoreBaselineCarrier(ctx, *baseline, publish, start)
}

func (s unixCarrierInstallation) Restore(ctx context.Context, body []byte) (resultErr error) {
	var removeErr error
	defer func() { resultErr = errors.Join(removeErr, resultErr) }()
	var baseline unixCarrierBaseline
	if err := decodeInstallJSON(bytes.NewReader(body), &baseline, 256<<10); err != nil {
		return err
	}
	if baseline.Candidate.Validate() != nil {
		return ErrInvalidRequest
	}
	s.request.Source = baseline.Candidate
	if err := s.verifyBaselineBytes(baseline); err != nil {
		return err // before anything is stopped or rewritten: a tampered pin changes nothing
	}
	// The candidate generation is removed; the baseline generation never stopped
	// serving and keeps all accepted streams. Only its descriptor is put back.
	canonical, err := deriveUnixCarrierConfig(s.request, s.paths)
	if err != nil {
		return err
	}
	if baseline.Carrier == nil || baseline.Carrier.Generation != canonical.Generation {
		removeErr, err = restoreAfterCandidate(ctx, canonical, baseline.Carrier, removeCarrierGeneration, func(c CarrierConfig) error { return c.Source.Verify(c.Executable) }, publishCarrierDescriptor, startCarrierIfStopped)
		if err != nil {
			return err
		}
	}
	current, err := readCarrierConfigFile(ctx, s.paths.instance)
	if err != nil && !installNotExistOnly(err) {
		return err
	}
	before, _ := json.Marshal(baseline.Carrier)
	now, _ := json.Marshal(func() *CarrierConfig {
		if err == nil {
			return &current
		}
		return nil
	}())
	if !bytes.Equal(before, now) {
		if baseline.Carrier != nil {
			c := *baseline.Carrier
			if c.Validate() != nil {
				return ErrInvalidRequest
			}
			if err := c.Source.Verify(c.Executable); err != nil {
				return err
			}
			if err := publishCarrierDescriptor(c); err != nil {
				return err
			}
		} else if err := os.Remove(carrierConfigPath(s.paths.instance)); err != nil && !installNotExistOnly(err) {
			return err
		}
	}
	currentMetadata, inspectErr := newInstallJournal(s.paths, s.request.Source)
	if inspectErr != nil {
		return inspectErr
	}
	sameBinary := baseline.Worker == nil && !currentMetadata.HadWorker
	if baseline.Worker != nil {
		sameBinary = baseline.Worker.Verify(s.paths.worker) == nil
	}
	if bytes.Equal(currentMetadata.PreviousMetadata, baseline.Metadata) && sameBinary {
		if baseline.CarrierOnly {
			return nil
		}
		if err := startBaselineHostd(ctx, s.request, s.paths, baseline.Worker); err != nil {
			return err
		}
		return s.finishFileRollback()
	}
	if baseline.CarrierOnly {
		return service.ErrLifecycleUncertain
	}
	// Keep what the candidate hostd wrote before it goes, so the activation failure names its cause.
	recordCandidateHostdOutput(ctx, s.request, s.paths)
	// The candidate hostd generation may hold the handed-over listeners: stop it
	// before the baseline generation restarts on the restored executable below.
	hostd, _, err := pendingInstallers(s.request, s.paths)
	if err != nil {
		return err
	}
	candidateHostd, err := hostd.NativeComponent(nil)
	if err != nil {
		return err
	}
	if err := candidateHostd.Stop(ctx); err != nil {
		return err
	}
	if baseline.Worker != nil {
		source := *baseline.Worker
		if source.Validate() != nil {
			return ErrInvalidRequest
		}
		pin := filepath.Join(filepath.Dir(s.paths.workerRollback), "pins", source.SHA256, "pb")
		if err := source.Verify(pin); err != nil {
			return err
		}
		if err := stageBinary(pin, s.paths.workerNext, source); err != nil {
			return err
		}
		//paperboat:allow-source-policy atomic-replacement owner=host-install reason=verified-binary-activation
		if err := os.Rename(s.paths.workerNext, s.paths.worker); err != nil {
			return err
		}
	} else if err := os.Remove(s.paths.worker); err != nil && !installNotExistOnly(err) {
		return err
	}
	if len(baseline.Metadata) > 0 {
		if err := atomicfile.Write(s.paths.metadata, baseline.Metadata, atomicfile.Options{Mode: 0600, OwnerUID: 0, OwnerGID: -1}); err != nil {
			return err
		}
	} else if err := os.Remove(s.paths.metadata); err != nil && !installNotExistOnly(err) {
		return err
	}
	if err := startBaselineHostd(ctx, s.request, s.paths, baseline.Worker); err != nil {
		return err
	}
	return s.finishFileRollback()
}

// verifyBaselineBytes proves the bytes a restore would put back are the baseline's own: the worker's retained pin
// (a carrier-only restore keeps the installed worker) and the baseline carrier's executable.
func (s unixCarrierInstallation) verifyBaselineBytes(baseline unixCarrierBaseline) error {
	if baseline.Worker != nil && !baseline.CarrierOnly {
		source := *baseline.Worker
		if source.Validate() != nil {
			return ErrInvalidRequest
		}
		if err := source.Verify(filepath.Join(filepath.Dir(s.paths.workerRollback), "pins", source.SHA256, "pb")); err != nil {
			return err
		}
	}
	if baseline.Carrier != nil {
		if baseline.Carrier.Validate() != nil {
			return ErrInvalidRequest
		}
		return baseline.Carrier.Source.Verify(baseline.Carrier.Executable)
	}
	return nil
}

// finishFileRollback ends a restore. The journal goes last and only after the native rollback succeeded: a
// failure here must leave it for the next start to retry (without it nothing retries, and every later install is
// refused as pending).
func (s unixCarrierInstallation) finishFileRollback() error {
	if err := updated.RollbackUnixNativeInstall(s.paths.updateState); err != nil {
		return err
	}
	if err := removeInstallFile(s.paths.workerNext); err != nil {
		return err
	}
	// hostd and the worker are back on the baseline: the journaled candidate's session owner is withdrawn now, while
	// the journal that names it still exists, so a kill or a failed withdraw leaves it for recovery to retry (GO-4E).
	if err := withdrawJournaledCandidate(context.Background(), s.paths, s.request.UID, journaledCandidateRunner); err != nil {
		return err
	}
	return removeJournal(s.paths.journal)
}

// journaledCandidateRunner runs the session-owner unit commands of withdrawJournaledCandidate; tests replace it.
var journaledCandidateRunner service.Runner = service.ExecRunner{}

// withdrawJournaledCandidate withdraws the session owner of the candidate the install journal names, as recovery
// does (withdrawInterruptedCandidate). No journal (a signed update keeps none): nothing to withdraw here.
func withdrawJournaledCandidate(ctx context.Context, paths installPaths, uid int, runner service.Runner) error {
	journal, err := loadJournal(paths.journal)
	if installNotExistOnly(err) {
		return nil
	}
	if err != nil {
		return err
	}
	request, active, err := recoveryRequest(paths, uid, journal)
	if errors.Is(err, errPendingUnreadable) {
		return nil // as recovery: the unprovable services and candidate stay, and the journal must not wedge on them
	}
	if err != nil {
		return err
	}
	if request.Schema == "" || active == journal.Source.SHA256 {
		return nil
	}
	catalog := sessionOwnerCatalogAt(paths, request)
	catalog.Runner = runner
	if _, err := os.Lstat(catalog.Root); installNotExistOnly(err) {
		return nil // no catalogue: no session owner was ever staged
	}
	// A descriptor whose contents are invalid stays for the inventory, as recovery reports it: keeping the journal
	// for it would fail every later restore and install until it is removed by hand. A file system error proves
	// nothing about the candidate, whose owner may still run: that keeps the journal for a retry.
	withdrawErr := withdrawCandidateOwner(ctx, paths.metadata, request.UID, catalog, journal.Source, journal.PreviousSessionOwner)
	if invalidDescriptorContents(withdrawErr) {
		withdrawErr = nil
	}
	pruneErr := pruneSessionOwnerPinsAt(ctx, catalog, paths, request.UID, request.StateRoot, active)
	if invalidDescriptorContents(pruneErr) {
		pruneErr = nil // the same invalid descriptor fails the catalogue read of the pin prune
	}
	return errors.Join(withdrawErr, pruneErr)
}

// invalidDescriptorContents is a sessionowner.ErrInvalid that carries no file system or system call error.
func invalidDescriptorContents(err error) bool {
	if !errors.Is(err, sessionowner.ErrInvalid) {
		return false
	}
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	var errno syscall.Errno
	return !errors.As(err, &pathErr) && !errors.As(err, &linkErr) && !errors.As(err, &syscallErr) && !errors.As(err, &errno)
}

// baselineHostd is the native view of the baseline hostd generation a rollback restores.
type baselineHostd interface {
	// Inspect reports whether the generation's job is registered and running.
	Inspect(context.Context) (service.NativeControllerStatus, error)
	// Register writes the generation's definition and registers it with the service manager.
	Register(context.Context) error
	Start(context.Context) error
}

type nativeBaselineHostd struct {
	native     service.NativeLifecycleController
	definition string
	component  *service.NativeTransactionalComponent
}

func (b nativeBaselineHostd) Inspect(ctx context.Context) (service.NativeControllerStatus, error) {
	return b.native.Inspect(ctx, b.definition)
}
func (b nativeBaselineHostd) Register(ctx context.Context) error { return b.component.Install(ctx) }
func (b nativeBaselineHostd) Start(ctx context.Context) error {
	return b.native.Start(ctx, b.definition)
}

// newBaselineHostd builds the baseline generation's hostd from its own source and the restored worker path.
var newBaselineHostd = func(request Request, paths installPaths, source installsource.Source, generation string) (baselineHostd, error) {
	controller, err := service.HostdController(request.Platform, generation, request.UID, service.ExecRunner{})
	if err != nil {
		return nil, err
	}
	native, ok := controller.(service.NativeLifecycleController)
	if !ok {
		return nil, service.ErrLifecycleInvalid
	}
	baseline := request
	baseline.Source = source
	installer, _, err := installersWithMaintenance(baseline, paths, false, false, nil)
	if err != nil {
		return nil, err
	}
	component, err := installer.NativeComponent(nil)
	if err != nil {
		return nil, err
	}
	return nativeBaselineHostd{native: native, definition: hostdGenerationDefinition(request.Platform, request.UID, generation), component: component}, nil
}

// Bounds on bringing the baseline hostd back; overridden in tests.
var (
	baselineHostdAttempts = 3
	baselineHostdWait     = 20 * time.Second
	baselineHostdPoll     = 500 * time.Millisecond
	// A baseline that handed its listeners over may still show as running while it exits (G-25: it died 2.4 s
	// after the rollback saw it running, and its clean exit kept launchd from restarting it).
	baselineHostdSettle = 5 * time.Second
)

// stayedRunning reports whether hostd keeps running for the settle window.
func stayedRunning(ctx context.Context, hostd baselineHostd) bool {
	return runsFor(ctx, hostd, baselineHostdSettle)
}

// runsFor reports whether hostd keeps running for the whole window.
func runsFor(ctx context.Context, hostd baselineHostd, window time.Duration) bool {
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(baselineHostdPoll):
		}
		status, err := hostd.Inspect(ctx)
		if err != nil || !status.Running {
			return false
		}
	}
	return true
}

// errBaselineHostdDown keeps a rollback unfinished (its journal stays for the next start to retry) while the
// baseline hostd does not run: a rollback that ends with no hostd leaves the machine unreachable.
var errBaselineHostdDown = errors.New("baseline hostd did not start after rollback")

// startBaselineHostd brings the baseline hostd generation back and returns nil only once it runs. A job the
// cutover booted out is re-registered from the baseline's definition; a stopped one is started; a same-source
// rollback restarts the generation the candidate step stopped. A baseline without a worker had no hostd.
func startBaselineHostd(ctx context.Context, request Request, paths installPaths, source *installsource.Source) error {
	if source == nil {
		return nil
	}
	generation, err := sourceGeneration(*source)
	if err != nil {
		return err
	}
	hostd, err := newBaselineHostd(request, paths, *source, generation)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < baselineHostdAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(errBaselineHostdDown, err)
		}
		status, err := hostd.Inspect(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if status.Running {
			if stayedRunning(ctx, hostd) {
				return nil
			}
			continue
		}
		if !status.Registered {
			if err := hostd.Register(ctx); err != nil {
				lastErr = err
				continue
			}
		}
		if err := hostd.Start(ctx); err != nil {
			lastErr = err
		}
		deadline := time.Now().Add(baselineHostdWait)
		for {
			status, err := hostd.Inspect(ctx)
			if err == nil && status.Running && stayedRunning(ctx, hostd) {
				return nil
			}
			if err != nil {
				lastErr = err
			}
			if !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return errors.Join(errBaselineHostdDown, ctx.Err())
			case <-time.After(baselineHostdPoll):
			}
		}
	}
	return errors.Join(errBaselineHostdDown, lastErr)
}

// candidateHostdOutput reads the candidate generation's recent output: its launchd log file, or its journal.
var candidateHostdOutput = func(ctx context.Context, request Request, generation string) ([]byte, error) {
	if request.Platform == "darwin" {
		return candidateoutput.ReadFileTail(service.RetiredGenerationLogPath(service.HostdLabel+"."+generation), 16384)
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unit := "paperboat-hostd-" + generation + ".service"
	output, err := service.ExecRunner{}.Output(readCtx, "journalctl", "--no-pager", "-o", "cat", "-n", "40", "-u", unit)
	return []byte(output), err
}

// recordCandidateHostdOutput is best effort: a rollback never waits on or fails for it.
func recordCandidateHostdOutput(ctx context.Context, request Request, paths installPaths) {
	generation, err := sourceGeneration(request.Source)
	if err != nil {
		return
	}
	output, err := candidateHostdOutput(ctx, request, generation)
	if err != nil && len(output) == 0 {
		output = []byte("(candidate hostd output unavailable: " + err.Error() + ")")
	}
	_ = candidateoutput.Record(paths.updateState, output)
}

// Bounds on proving the candidate hostd generation serves before an update counts as done; tests shorten them.
var (
	candidateHostdStartWait = 45 * time.Second // launchd throttles a failed job's relaunch to 10 s
	candidateHostdStable    = 12 * time.Second
)

// candidateHostdProbe asks the local hostd endpoint whether it is live and runs version.
var candidateHostdProbe = func(ctx context.Context, address, version string) error {
	probe, err := service.NewHTTPVersionReadinessProbe("http://"+address+"/healthz", version)
	if err != nil {
		return err
	}
	return probe(ctx)
}

// errCandidateHostdDown fails an update whose own hostd generation does not keep running.
var errCandidateHostdDown = errors.New("the new version's hostd did not keep running")

// confirmCandidateHostd is the update's hostd gate, shared by every Unix update path: the candidate's own hostd
// generation must run, keep running past a crash-relaunch interval (launchd relaunches a failed job after 10 s,
// systemd after 5 s), and the local endpoint must answer. The readiness probe alone is not enough: during the
// handover the old generation still holds the listeners and answers it (a test Mac 12-01: a candidate whose hostd
// exited 1 at once was reported updated, and the machine was unreachable).
func confirmCandidateHostd(ctx context.Context, request Request, paths installPaths, parked bool) error {
	generation, err := sourceGeneration(request.Source)
	if err != nil {
		return err
	}
	hostd, err := newBaselineHostd(request, paths, request.Source, generation)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(candidateHostdStartWait)
	for {
		status, err := hostd.Inspect(ctx)
		if err == nil && status.Running {
			break
		}
		if !time.Now().Before(deadline) {
			return errors.Join(errCandidateHostdDown, err)
		}
		select {
		case <-ctx.Done():
			return errors.Join(errCandidateHostdDown, ctx.Err())
		case <-time.After(baselineHostdPoll):
		}
	}
	if !runsFor(ctx, hostd, candidateHostdStable) {
		return errCandidateHostdDown
	}
	if parked {
		return nil // parked: no healthz to answer, and the previous generation was stopped, not handed over
	}
	// The previous generation may answer until it has handed its listeners over: wait, within the start bound,
	// for the candidate's own version to answer.
	answerDeadline := time.Now().Add(candidateHostdStartWait)
	for {
		err := candidateHostdProbe(ctx, request.HelperListenAddress, request.Source.Version)
		if err == nil {
			return nil
		}
		if !time.Now().Before(answerDeadline) {
			return errors.Join(errCandidateHostdDown, err)
		}
		select {
		case <-ctx.Done():
			return errors.Join(errCandidateHostdDown, ctx.Err())
		case <-time.After(baselineHostdPoll):
		}
	}
}

// installedHostdBound bounds one self-heal attempt while the reconcile pass holds the update lock.
var installedHostdBound = 45 * time.Second

// ensureInstalledHostd starts (re-registering if needed) the installed generation's hostd when it is not running.
func ensureInstalledHostd(ctx context.Context, request Request, paths installPaths) error {
	generation, err := sourceGeneration(request.Source)
	if err != nil {
		return err
	}
	hostd, err := newBaselineHostd(request, paths, request.Source, generation)
	if err != nil {
		return err
	}
	if status, err := hostd.Inspect(ctx); err == nil && status.Running {
		return nil
	}
	healCtx, cancel := context.WithTimeout(ctx, installedHostdBound)
	defer cancel()
	return startBaselineHostd(healCtx, request, paths, &request.Source)
}

// Stage the verified replacement while the current runtime can still serve.
// Only promotion and service activation belong in the stopped interval.
func stageAndStopUnixRuntimeRoles(ctx context.Context, request Request, paths installPaths, host, hostd, updater *service.Installer, prepare func(context.Context) error) error {
	if err := stageBinary(request.Executable, paths.workerNext, request.Source); err != nil {
		return err
	}
	if host != nil {
		if err := request.Source.Verify(host.ExecutablePath()); err != nil {
			return err
		}
	}
	return prepareUnixRuntimeCutover(ctx, host, hostd, updater, prepare)
}

// prepareUnixRuntimeCutover owns native service work at the admission boundary.
func prepareUnixRuntimeCutover(ctx context.Context, host, hostd, updater *service.Installer, prepare func(context.Context) error) error {
	if host != nil {
		if err := host.Install(ctx); err != nil {
			return err
		}
	}
	// systemd publication does not start a process. Prepare declarations while
	// the old hostd still serves; launchd bootstrap starts absent jobs, so its
	// declarations remain in the activation phase.
	if runtime.GOOS == "linux" {
		for _, installer := range []*service.Installer{hostd, updater} {
			if installer == nil {
				continue
			}
			component, err := installer.NativeComponent(nil)
			if err != nil {
				return err
			}
			if err := component.Install(ctx); err != nil {
				return err
			}
		}
	}
	if err := prepare(ctx); err != nil {
		return err
	}
	return stopUnixRuntimeRoles(ctx, nil, hostd, updater)
}

// stopUnixRuntimeRoles stops roles in dependency order. hostd is a generation's
// own unit: on an update it names the candidate, which is not running, so the
// serving generation keeps running until it hands its listeners over.
// Resolve every component before stopping any serving process.
func stopUnixRuntimeRoles(ctx context.Context, host, hostd, updater *service.Installer) error {
	components := make([]*service.NativeTransactionalComponent, 0, 3)
	for _, installer := range []*service.Installer{updater, hostd, host} {
		if installer == nil {
			continue
		}
		component, err := installer.NativeComponent(nil)
		if err != nil {
			return err
		}
		components = append(components, component)
	}
	for _, component := range components {
		if err := component.Stop(ctx); err != nil {
			return err
		}
	}
	return nil
}
func applyUnixNativeRoles(ctx context.Context, host, hostd, updater *service.Installer, address string) error {
	return activateUnixNativeRoles(ctx, host, hostd, updater, address, true)
}

// activateUnixNativeRoles starts the roles. A new hostd generation imports the
// serving generation's listeners (PAPERBOAT_HOSTD_HANDOVER_SOCKET) and reports
// ready to systemd only once it serves them.
func activateUnixNativeRoles(ctx context.Context, host, hostd, updater *service.Installer, address string, publish bool) error {
	// Terminal recovery must not wait for the independent power-policy service.
	for _, installer := range []*service.Installer{hostd, host, updater} {
		if installer == nil {
			continue
		}
		var probe func(context.Context) error
		if installer == hostd && address != "" {
			var err error
			probe, err = service.NewHTTPReadinessProbe("http://" + address + "/healthz")
			if err != nil {
				return err
			}
		}
		component, err := installer.NativeComponent(probe)
		if err != nil {
			return err
		}
		if publish {
			if err := component.Install(ctx); err != nil {
				return err
			}
		}
		if err := component.Start(ctx); err != nil {
			return err
		}
		if err := component.CheckReadiness(ctx); err != nil {
			return err
		}
	}
	return nil
}

// reconcileInstalledCarrier keeps the active carrier generation running, retires and removes every other carrier and
// hostd generation (sweepGenerations), then every pin nothing names.
// carrierReconcileBound bounds how long one reconcile pass waits for the active carrier while it holds the update lock.
const carrierReconcileBound = 5 * time.Second

func reconcileInstalledCarrier(ctx context.Context, instance string, _ ...func(context.Context, string) ([]string, error)) (resultErr error) {
	if !validUnixCarrierInstance(instance) {
		return ErrInvalidRequest
	}
	paths := platformPaths()
	// A periodic pass skips while an update holds the lock (the next tick retries): waiting hit the pass bound every
	// 2 minutes through an activation's stability window and logged service_failed deadline_exceeded (smoke 11-26).
	lock, err := updated.TryLockUnixNativeInstall(paths.updateState)
	if errors.Is(err, updated.ErrActivationPending) {
		return nil
	}
	if err != nil {
		return err
	}
	if lock != nil {
		defer func() { resultErr = errors.Join(resultErr, lock.Close()) }()
	}
	request, err := loadRecordedInstall(paths.metadata)
	if err != nil {
		return err
	}
	request.Executable = paths.worker
	hostd, updater, err := pendingInstallers(request, paths)
	if err != nil {
		return err
	}
	var host *service.Installer
	host, err = hostInstallerWithMissing(request, paths, true)
	if err != nil {
		return err
	}
	lifecycle, err := newLifecycleManagerWithCarrierScope(request, paths, host, hostd, updater, true)
	if err != nil {
		return err
	}
	if err := lifecycle.RequireRecovered(ctx); err != nil {
		return hostInstallFailure("native installation recovery is required before carrier reconciliation", err)
	}
	active, err := ReadCarrierConfig(ctx)
	if err != nil {
		return err
	}
	if active.UID != request.UID || active.GID != request.GID {
		return hostInstallFailure("the active carrier does not belong to the installed operator account", ErrInvalidRequest)
	}
	// The update lock is held for this pass: a carrier that does not come up must not hold it for long.
	ensureCtx, cancel := context.WithTimeout(ctx, carrierReconcileBound)
	defer cancel()
	if err := EnsureExistingCarrier(ensureCtx, active); err != nil {
		return err
	}
	// Self-heal: whatever left the installed hostd stopped or booted out (G-25: a rollback ended with none), this
	// pass brings it back instead of leaving the machine unreachable until the next update.
	healErr := ensureInstalledHostd(ctx, request, paths)
	err = errors.Join(healErr, sweepGenerations(ctx, request, active.Generation, false))
	// Pins go last in the same pass: a generation's pin outlives it until nothing names it any more (a test VM F14-04:
	// the replaced build's pin stayed after its drain, once the install's own inventory had run).
	catalog, _, catalogErr := sessionOwnerCatalog(request)
	if catalogErr != nil {
		return errors.Join(err, catalogErr)
	}
	return errors.Join(err, pruneSessionOwnerPinsAt(ctx, catalog, paths, request.UID, request.StateRoot, request.Source.SHA256))
}

// RestorePriorNativeRuntime restarts an exact protected pre-cutover baseline
// after installation replacement has already restored its files/definitions.
// It never creates a carrier or interprets a release-version heuristic.
func RestorePriorNativeRuntime(ctx context.Context, previous Request) error {
	return restorePriorNativeRuntime(ctx, previous, false)
}

func restorePriorNativeRuntime(ctx context.Context, previous Request, nativeLockHeld bool) error {
	paths := platformPaths()
	installed, err := loadInstallMetadata(paths.metadata, previous.UID)
	if err != nil {
		return err
	}
	if installed.Source != previous.Source {
		return ErrInvalidRequest
	}
	if installed.SessionOwnerGeneration != "" {
		return repairUnix(ctx, installed, nativeLockHeld)
	}
	if _, err := readCarrierConfigFile(ctx, paths.instance); err == nil {
		return ErrInvalidRequest
	} else if !installNotExistOnly(err) {
		return err
	}
	if err := installed.Source.Verify(paths.worker); err != nil {
		return err
	}
	hostd, updater, err := pendingInstallers(installed, paths)
	if err != nil {
		return err
	}
	var host *service.Installer
	host, err = hostInstallerWithMissing(installed, paths, true)
	if err != nil {
		return err
	}
	// Terminal recovery must not wait for the independent power-policy service.
	for _, installer := range []*service.Installer{hostd, host, updater} {
		if installer == nil {
			continue
		}
		component, err := installer.NativeComponent(nil)
		if err != nil {
			return err
		}
		state, err := component.Inspect(ctx)
		if err != nil {
			return err
		}
		if !state.Installed {
			continue
		}
		if err := component.Start(ctx); err != nil {
			return err
		}
	}
	probe, err := service.NewHTTPReadinessProbe("http://" + installed.HelperListenAddress + "/healthz")
	if err != nil {
		return err
	}
	component, err := hostd.NativeComponent(probe)
	if err != nil {
		return err
	}
	return component.CheckReadiness(ctx)
}

// publishUnixControlLifetime runs only inside the captured native lifecycle
// transaction, before any hostd stop. It changes no carrier source or capability.
func publishUnixControlLifetime(ctx context.Context, paths installPaths, hostd *service.Installer, cold bool) error {
	if runtime.GOOS != "linux" || cold {
		return nil
	}
	c, err := readCarrierConfigFile(ctx, paths.instance)
	if err != nil {
		return err
	}
	carrier, err := carrierInstaller(c)
	if err != nil {
		return err
	}
	if err := verifyCarrierNativeCustody(c, carrier); err != nil {
		return err
	}
	if err := carrier.PublishDefinition(ctx); err != nil {
		return err
	}
	if err := hostd.PublishDefinition(ctx); err != nil {
		return err
	}
	if err := (service.ExecRunner{}).Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return verifyCarrierNative(c, carrier)
}
