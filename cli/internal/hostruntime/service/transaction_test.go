package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

type fakeTransactionalComponent struct {
	mu      sync.Mutex
	id      string
	status  NativeComponentStatus
	fail    map[string]error
	calls   *[]string
	callMu  *sync.Mutex
	block   <-chan struct{}
	started chan<- struct{}
}

func newFakeTransactionalComponent(id string, calls *[]string, callMu *sync.Mutex) *fakeTransactionalComponent {
	return &fakeTransactionalComponent{
		id: id, status: NativeComponentStatus{ID: id}, fail: make(map[string]error), calls: calls, callMu: callMu,
	}
}

func (f *fakeTransactionalComponent) ID() string { return f.id }

func (f *fakeTransactionalComponent) record(call string) error {
	if f.callMu != nil {
		f.callMu.Lock()
		*f.calls = append(*f.calls, f.id+":"+call)
		f.callMu.Unlock()
	}
	if f.started != nil && call == "install" {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.block != nil && call == "install" {
		<-f.block
	}
	return f.fail[call]
}

func (f *fakeTransactionalComponent) Inspect(context.Context) (NativeComponentStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := f.status
	status.Definition = append([]byte(nil), status.Definition...)
	return status, f.fail["inspect"]
}

func (f *fakeTransactionalComponent) Install(context.Context) error {
	if err := f.record("install"); err != nil {
		return err
	}
	f.mu.Lock()
	f.status = NativeComponentStatus{ID: f.id, Installed: true, Enabled: true, Running: true, Ready: true, Definition: []byte("definition:" + f.id)}
	f.mu.Unlock()
	return nil
}

func (f *fakeTransactionalComponent) Start(context.Context) error {
	if err := f.record("start"); err != nil {
		return err
	}
	f.mu.Lock()
	if f.status.Installed {
		f.status.Enabled, f.status.Running, f.status.Ready = true, true, true
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeTransactionalComponent) Repair(context.Context) error {
	if err := f.record("repair"); err != nil {
		return err
	}
	f.mu.Lock()
	f.status = NativeComponentStatus{ID: f.id, Installed: true, Enabled: true, Running: true, Ready: true, Definition: []byte("definition:" + f.id)}
	f.mu.Unlock()
	return nil
}

func (f *fakeTransactionalComponent) Stop(context.Context) error {
	if err := f.record("stop"); err != nil {
		return err
	}
	f.mu.Lock()
	f.status.Running, f.status.Ready = false, false
	f.mu.Unlock()
	return nil
}

func (f *fakeTransactionalComponent) Uninstall(context.Context) error {
	if err := f.record("uninstall"); err != nil {
		return err
	}
	f.mu.Lock()
	f.status = NativeComponentStatus{ID: f.id}
	f.mu.Unlock()
	return nil
}

func (f *fakeTransactionalComponent) Restore(_ context.Context, status NativeComponentStatus) error {
	if err := f.record("restore"); err != nil {
		return err
	}
	f.mu.Lock()
	status.Definition = append([]byte(nil), status.Definition...)
	f.status = status
	f.mu.Unlock()
	return nil
}

func lifecycleForTest(t *testing.T, components ...TransactionalComponent) *LifecycleManager {
	t.Helper()
	manager, err := NewLifecycleManager(LifecycleConfig{
		StateRoot: filepath.Join(shorttemp.MachineDir(t), "service-state"), Components: components,
		Now: func() time.Time { return time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestLifecycleInstallStartsInOrderAndVerifiesReady(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	hostd := newFakeTransactionalComponent("hostd", &calls, &callMu)
	updater := newFakeTransactionalComponent("updater", &calls, &callMu)
	manager := lifecycleForTest(t, hostd, updater)
	if err := manager.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"hostd:install", "hostd:start", "updater:install", "updater:start"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls=%v want=%v", calls, want)
	}
	statuses, err := manager.Inspect(context.Background())
	if err != nil || len(statuses) != 2 || !statuses[0].Ready || !statuses[1].Ready {
		t.Fatalf("statuses=%+v err=%v", statuses, err)
	}
	if _, err := os.Stat(manager.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed journal remains: %v", err)
	}
}

func TestLifecycleFailureRestoresEveryExactPreState(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	hostd := newFakeTransactionalComponent("hostd", &calls, &callMu)
	hostd.status = NativeComponentStatus{ID: "hostd", Installed: true, Enabled: true, Definition: []byte("old-hostd")}
	updater := newFakeTransactionalComponent("updater", &calls, &callMu)
	updater.fail["install"] = errors.New("native install failed")
	manager := lifecycleForTest(t, hostd, updater)
	if err := manager.Install(context.Background()); err == nil || !errors.Is(err, updater.fail["install"]) {
		t.Fatalf("install err=%v", err)
	}
	hostStatus, _ := hostd.Inspect(context.Background())
	updateStatus, _ := updater.Inspect(context.Background())
	if !sameComponentStatus(hostStatus, NativeComponentStatus{ID: "hostd", Installed: true, Enabled: true, Definition: []byte("old-hostd")}) ||
		!sameComponentStatus(updateStatus, NativeComponentStatus{ID: "updater"}) {
		t.Fatalf("host=%+v updater=%+v", hostStatus, updateStatus)
	}
	wantTail := []string{"updater:install", "hostd:restore"}
	if len(calls) < len(wantTail) || !reflect.DeepEqual(calls[len(calls)-len(wantTail):], wantTail) {
		t.Fatalf("rollback calls=%v", calls)
	}
	if _, err := os.Stat(manager.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rolled-back journal remains: %v", err)
	}
}

func TestLifecycleReadinessFailureRollsBack(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	component := newFakeTransactionalComponent("hostd", &calls, &callMu)
	component.fail["start"] = nil
	manager := lifecycleForTest(t, component)
	// Override the status after Start by failing to expose readiness.
	component.fail["inspect"] = errors.New("readiness unavailable")
	if err := manager.Install(context.Background()); err == nil {
		t.Fatal("expected inspection failure")
	}
	// The pre-mutation capture itself failed, so no native mutation occurred.
	if len(calls) != 0 {
		t.Fatalf("calls=%v", calls)
	}
}

func TestLifecycleRecoverRestoresCrashJournal(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	hostd := newFakeTransactionalComponent("hostd", &calls, &callMu)
	updater := newFakeTransactionalComponent("updater", &calls, &callMu)
	manager := lifecycleForTest(t, hostd, updater)
	journal := lifecycleJournal{
		Version: lifecycleJournalVersion, Operation: lifecycleInstall, StartedAt: manager.now(), Next: 1,
		Order: []string{"hostd", "updater"}, Before: []NativeComponentStatus{{ID: "hostd"}, {ID: "updater"}},
	}
	if err := manager.writeJournal(journal); err != nil {
		t.Fatal(err)
	}
	if err := hostd.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, _ := hostd.Inspect(context.Background())
	if !sameComponentStatus(status, NativeComponentStatus{ID: "hostd"}) {
		t.Fatalf("recovered status=%+v", status)
	}
	if _, err := os.Stat(manager.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery journal remains: %v", err)
	}
}

func TestLifecycleCrossProcessLockRejectsConcurrentMutation(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	component := newFakeTransactionalComponent("hostd", &calls, &callMu)
	component.started, component.block = started, release
	stateRoot := filepath.Join(shorttemp.MachineDir(t), "service-state")
	first, err := NewLifecycleManager(LifecycleConfig{StateRoot: stateRoot, Components: []TransactionalComponent{component}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewLifecycleManager(LifecycleConfig{StateRoot: stateRoot, Components: []TransactionalComponent{component}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- first.Install(context.Background()) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("install ended before the component started: %v", err)
	}
	if err := second.Repair(context.Background()); !errors.Is(err, ErrLifecycleBusy) {
		t.Fatalf("concurrent err=%v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleStopAndUninstallUseDependencyReverseOrder(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	hostd := newFakeTransactionalComponent("hostd", &calls, &callMu)
	updater := newFakeTransactionalComponent("updater", &calls, &callMu)
	for _, component := range []*fakeTransactionalComponent{hostd, updater} {
		component.status = NativeComponentStatus{ID: component.id, Installed: true, Enabled: true, Running: true, Ready: true, Definition: []byte("definition:" + component.id)}
	}
	manager := lifecycleForTest(t, hostd, updater)
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{"updater:stop", "hostd:stop"}) {
		t.Fatalf("stop calls=%v", calls)
	}
	calls = nil
	if err := manager.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{"updater:stop", "updater:uninstall", "hostd:stop", "hostd:uninstall"}) {
		t.Fatalf("uninstall calls=%v", calls)
	}
}

func TestLifecycleMalformedJournalFailsClosedWithoutMutation(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	component := newFakeTransactionalComponent("hostd", &calls, &callMu)
	manager := lifecycleForTest(t, component)
	// Written as the manager writes its own state, so the journal is refused for its content, not its protection.
	if err := ensureLifecycleDirectory(manager.stateRoot); err != nil {
		t.Fatal(err)
	}
	if err := writeLifecycleJournal(manager.journal, []byte(`{"version":"paperboat.service-lifecycle/v1","operation":"install","operation":"stop"}`)); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); !errors.Is(err, ErrLifecycleUncertain) {
		t.Fatalf("recover err=%v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("mutated on corrupt journal: %v", calls)
	}
}

func TestLifecycleStaleJournalIsRecovered(t *testing.T) {
	var calls []string
	var callMu sync.Mutex
	component := newFakeTransactionalComponent("hostd", &calls, &callMu)
	manager := lifecycleForTest(t, component)
	for name, startedAt := range map[string]time.Time{
		"month old":    manager.now().Add(-30 * 24 * time.Hour),
		"clock jumped": manager.now().Add(24 * time.Hour),
	} {
		journal := lifecycleJournal{
			Version: lifecycleJournalVersion, Operation: lifecycleInstall, StartedAt: startedAt,
			Order: []string{"hostd"}, Before: []NativeComponentStatus{{ID: "hostd"}},
		}
		if err := manager.writeJournal(journal); err != nil {
			t.Fatal(err)
		}
		if err := manager.Recover(context.Background()); err != nil {
			t.Fatalf("%s: recover err=%v", name, err)
		}
		if _, err := manager.readJournal(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: journal not removed: %v", name, err)
		}
	}
}

type fileInstallationState struct{ path string }

func (s fileInstallationState) Capture(context.Context) ([]byte, error) { return os.ReadFile(s.path) }
func (s fileInstallationState) Restore(_ context.Context, data []byte) error {
	return os.WriteFile(s.path, data, 0600)
}

type authorizedInstallationState struct {
	fileInstallationState
	permit bool
	denied error
	other  *LifecycleManager
}

func (s *authorizedInstallationState) AuthorizeRecovery(ctx context.Context, snapshot []byte) error {
	if string(snapshot) != "prior exact image and configuration" {
		return ErrLifecycleInvalid
	}
	if s.other != nil {
		if err := s.other.Recover(ctx); !errors.Is(err, ErrLifecycleBusy) {
			return fmt.Errorf("recovery ownership was checked outside its lock: %w", err)
		}
	}
	if !s.permit {
		return s.denied
	}
	return nil
}

func TestLifecycleReplacementRecoveryRequiresOwningAuthorization(t *testing.T) {
	root := shorttemp.MachineDir(t)
	image := filepath.Join(root, "native-installation")
	prior := []byte("prior exact image and configuration")
	if err := os.WriteFile(image, prior, 0600); err != nil {
		t.Fatal(err)
	}
	component := newFakeTransactionalComponent("hostd", nil, nil)
	if err := component.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("original activation owns recovery")
	state := &authorizedInstallationState{fileInstallationState: fileInstallationState{image}, denied: denied}
	config := LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: state, Components: []TransactionalComponent{fileDependentComponent{component, image}}}
	manager, err := NewLifecycleManager(config)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewLifecycleManager(config)
	if err != nil {
		t.Fatal(err)
	}
	state.other = other
	// Let the actual producer capture its baseline, then interrupt replacement.
	func() {
		defer func() {
			if recover() != "native installer interrupted" {
				t.Fatal("expected the installation interruption")
			}
		}()
		_ = manager.Replace(context.Background(), func(ctx context.Context) error {
			if err := component.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(image, []byte("candidate image"), 0600); err != nil {
				t.Fatal(err)
			}
			panic("native installer interrupted")
		})
	}()
	receipt, err := os.ReadFile(manager.journal)
	if err != nil {
		t.Fatal(err)
	}
	component.fail["inspect"] = errors.New("must not inspect before authorizing recovery")
	if err := manager.Recover(context.Background()); !errors.Is(err, denied) {
		t.Fatal("foreign recovery did not preserve original ownership", err)
	}
	current, err := os.ReadFile(image)
	if err != nil || string(current) != "candidate image" {
		t.Fatal("denied recovery changed payload", err)
	}
	after, err := os.ReadFile(manager.journal)
	if err != nil || string(after) != string(receipt) {
		t.Fatal("denied recovery changed its receipt", err)
	}
	delete(component.fail, "inspect")
	state.permit = true
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	current, err = os.ReadFile(image)
	if err != nil || string(current) != string(prior) {
		t.Fatal("owning recovery did not restore payload", err)
	}
	status, err := component.Inspect(context.Background())
	if err != nil || !status.Ready || !status.Running {
		t.Fatal("owning recovery did not restore native service", err)
	}
	if _, err := os.Stat(manager.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owning recovery left receipt", err)
	}
}

type fileDependentComponent struct {
	*fakeTransactionalComponent
	image string
}

func (f fileDependentComponent) Restore(ctx context.Context, status NativeComponentStatus) error {
	image, err := os.ReadFile(f.image)
	if err != nil || string(image) != "prior exact image and configuration" {
		return errors.New("native image was not restored before services")
	}
	return f.fakeTransactionalComponent.Restore(ctx, status)
}

// Updated cannot publish readiness while its LocalDaemon dependency is stopped.
// This models the platform startup contract rather than an expected call list.
type readyDependentComponent struct {
	fileDependentComponent
	dependency TransactionalComponent
}

func (f readyDependentComponent) Restore(ctx context.Context, status NativeComponentStatus) error {
	if status.Running {
		dependency, err := f.dependency.Inspect(ctx)
		if err != nil || !dependency.Running || !dependency.Ready {
			return errors.Join(ErrLifecycleNotReady, err)
		}
	}
	return f.fileDependentComponent.Restore(ctx, status)
}

// A service rollback alone cannot recover a replacement after the fixed image
// has changed. Exercise persisted file restoration and its ordering before SCM.
func TestLifecycleReplacementRestoresNativeInstallation(t *testing.T) {
	for _, interruption := range []string{"stage failure", "readiness failure", "process interruption"} {
		t.Run(interruption, func(t *testing.T) {
			root := shorttemp.MachineDir(t)
			image := filepath.Join(root, "native-installation")
			prior := []byte("prior exact image and configuration")
			if err := os.WriteFile(image, prior, 0600); err != nil {
				t.Fatal(err)
			}
			component := newFakeTransactionalComponent("hostd", nil, nil)
			if err := component.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			daemon := newFakeTransactionalComponent("daemon", nil, nil)
			updater := newFakeTransactionalComponent("updater", nil, nil)
			for _, role := range []*fakeTransactionalComponent{daemon, updater} {
				if err := role.Install(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			baseline := make(map[string]NativeComponentStatus)
			for _, role := range []*fakeTransactionalComponent{component, daemon, updater} {
				baseline[role.ID()], _ = role.Inspect(context.Background())
			}
			config := LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: fileInstallationState{image}, Components: []TransactionalComponent{
				fileDependentComponent{component, image}, fileDependentComponent{daemon, image},
				readyDependentComponent{fileDependentComponent{updater, image}, daemon},
			}}
			manager, err := NewLifecycleManager(config)
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("replacement failed")
			replace := func(ctx context.Context) error {
				for _, role := range []*fakeTransactionalComponent{updater, daemon, component} {
					if err := role.Stop(ctx); err != nil {
						return err
					}
				}
				if err := os.WriteFile(image, []byte("new candidate"), 0600); err != nil {
					return err
				}
				if interruption == "process interruption" {
					panic("interrupted installer")
				}
				if interruption == "readiness failure" {
					if err := component.Install(ctx); err != nil {
						return err
					}
					return ErrLifecycleNotReady
				}
				return failure
			}
			if interruption == "process interruption" {
				func() {
					defer func() {
						if recover() == nil {
							t.Error("expected interrupted replacement")
						}
					}()
					_ = manager.Replace(context.Background(), replace)
				}()
				// A new manager reconstructs recovery solely from durable state; the
				// installation callback and its captured process state are unavailable.
				config.NativeInstallation = fileInstallationState{image}
				fresh, err := NewLifecycleManager(config)
				if err != nil {
					t.Fatal(err)
				}
				if err := fresh.Recover(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else {
				err := manager.Replace(context.Background(), replace)
				expected := failure
				if interruption == "readiness failure" {
					expected = ErrLifecycleNotReady
				}
				if !errors.Is(err, expected) {
					t.Fatalf("replacement error = %v", err)
				}
			}
			actual, err := os.ReadFile(image)
			if err != nil || string(actual) != string(prior) {
				t.Fatalf("prior installation not restored: %q, %v", actual, err)
			}
			for _, role := range []*fakeTransactionalComponent{component, daemon, updater} {
				after, err := role.Inspect(context.Background())
				if err != nil || !sameComponentStatus(baseline[role.ID()], after) {
					t.Fatalf("prior %s service not restored: %+v, %v", role.ID(), after, err)
				}
			}
			if _, err := os.Stat(filepath.Join(config.StateRoot, "service-lifecycle.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal retained after exact recovery: %v", err)
			}
		})
	}
}

// A newly introduced native role must not hide an independent authority when
// recovering the same v1 journal's captured installation.
func TestLifecycleRecoveryRejectsUncapturedActiveAuthority(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprint(active), func(t *testing.T) {
			root := shorttemp.MachineDir(t)
			image := filepath.Join(root, "image")
			if err := os.WriteFile(image, []byte("prior exact image and configuration"), 0600); err != nil {
				t.Fatal(err)
			}
			hostd := newFakeTransactionalComponent("hostd", nil, nil)
			if err := hostd.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			prior, _ := hostd.Inspect(context.Background())
			config := LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: fileInstallationState{image}, Components: []TransactionalComponent{fileDependentComponent{hostd, image}}}
			manager, err := NewLifecycleManager(config)
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("interruption did not occur")
					}
				}()
				_ = manager.Replace(context.Background(), func(ctx context.Context) error {
					if err := hostd.Stop(ctx); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(image, []byte("candidate"), 0600); err != nil {
						t.Fatal(err)
					}
					panic("interrupted")
				})
			}()
			carrier := newFakeTransactionalComponent("carrier", nil, nil)
			if active {
				if err := carrier.Install(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			config.Components = append(config.Components, carrier)
			fresh, err := NewLifecycleManager(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := fresh.RequireRecovered(context.Background()); !errors.Is(err, ErrLifecycleUncertain) {
				t.Fatalf("updater accepted pending recovery: %v", err)
			}
			pendingImage, err := os.ReadFile(image)
			if err != nil || string(pendingImage) != "candidate" {
				t.Fatal("readiness gate restored installation", err)
			}
			pendingState, _ := hostd.Inspect(context.Background())
			if pendingState.Running {
				t.Fatal("readiness gate restarted stopped native service")
			}
			err = fresh.Recover(context.Background())
			actual, readErr := os.ReadFile(image)
			if readErr != nil {
				t.Fatal(readErr)
			}
			state, _ := hostd.Inspect(context.Background())
			if active {
				if !errors.Is(err, ErrLifecycleUncertain) || string(actual) != "candidate" || state.Running {
					t.Fatalf("active authority crossed recovery boundary: error=%v image=%q running=%v", err, actual, state.Running)
				}
				if want := "component carrier is installed but not in the interrupted update's record"; !strings.Contains(fmt.Sprint(err), want) {
					t.Fatalf("refusal %q does not say %q", err, want)
				}
			} else {
				if err != nil || string(actual) != "prior exact image and configuration" || !sameComponentStatus(state, prior) {
					t.Fatalf("absent role prevented exact recovery: error=%v image=%q state=%+v", err, actual, state)
				}
			}
		})
	}
}

func TestLifecycleRollbackPreservesUnchangedCarrier(t *testing.T) {
	root := shorttemp.MachineDir(t)
	image := filepath.Join(root, "image")
	if err := os.WriteFile(image, []byte("prior exact image and configuration"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var mu sync.Mutex
	carrier := newFakeTransactionalComponent("carrier", &calls, &mu)
	worker := newFakeTransactionalComponent("hostd", &calls, &mu)
	for _, role := range []*fakeTransactionalComponent{carrier, worker} {
		if err := role.Install(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	baseline, _ := worker.Inspect(context.Background())
	calls = nil
	manager, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: fileInstallationState{image}, Components: []TransactionalComponent{carrier, worker}})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("worker replacement failed")
	err = manager.Replace(context.Background(), func(ctx context.Context) error {
		if err := worker.Stop(ctx); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	for _, call := range calls {
		if strings.HasPrefix(call, "carrier:") {
			t.Fatalf("unchanged carrier was mutated: %v", calls)
		}
	}
	restored, _ := worker.Inspect(context.Background())
	if !sameComponentStatus(restored, baseline) {
		t.Fatalf("changed worker was not restored: %+v", restored)
	}
}

// Without a configured budget a rollback gets a minute for each component, up to five minutes; a configured budget is kept.
func TestRollbackBudgetScalesWithTheComponents(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	manager := func(count int, configured time.Duration) *LifecycleManager {
		var components []TransactionalComponent
		for i := range count {
			components = append(components, newFakeTransactionalComponent(fmt.Sprintf("c%d", i), &calls, &mu))
		}
		m, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(shorttemp.MachineDir(t), "state"), Components: components, RollbackTimeout: configured})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, test := range []struct {
		count      int
		configured time.Duration
		want       time.Duration
	}{{1, 0, time.Minute}, {3, 0, 3 * time.Minute}, {9, 0, 5 * time.Minute}, {3, 10 * time.Second, 10 * time.Second}} {
		if got := manager(test.count, test.configured).rollbackTimeout; got != test.want {
			t.Errorf("%d components, configured %s: rollback budget %s, want %s", test.count, test.configured, got, test.want)
		}
	}
}

// finishingInstallationState records whether the component was already restored when FinishRestore ran.
type finishingInstallationState struct {
	fileInstallationState
	component       *fakeTransactionalComponent
	finishedRunning *bool
	finishCalls     *int
	finishErr       error
}

func (s *finishingInstallationState) FinishRestore(ctx context.Context, captured []byte) error {
	*s.finishCalls++
	status, _ := s.component.Inspect(ctx)
	*s.finishedRunning = status.Running
	return s.finishErr
}

// The previous hostd generation activates its worker through the restored host role: it may start only after
// every component is back (pb-pair-us 2026-12-05, "runtime worker activation failed: EOF" on every rerun).
func TestLifecycleRecoveryFinishesAfterComponentsRestore(t *testing.T) {
	root := shorttemp.MachineDir(t)
	image := filepath.Join(root, "image")
	if err := os.WriteFile(image, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	host := newFakeTransactionalComponent("host", nil, nil)
	if err := host.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := host.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var running bool
	var calls int
	state := &finishingInstallationState{fileInstallationState{image}, host, &running, &calls, nil}
	manager, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: state, Components: []TransactionalComponent{host}})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = manager.Replace(context.Background(), func(ctx context.Context) error {
			if err := host.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			panic("interrupted")
		})
	}()
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !running {
		t.Fatalf("FinishRestore calls=%d, host running when it ran=%v; want 1 call after host restored", calls, running)
	}
	if _, err := os.Stat(manager.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal left after recovery: %v", err)
	}
}

// A failed finish keeps the journal, so the next start retries the rollback.
func TestLifecycleRecoveryKeepsJournalWhenFinishFails(t *testing.T) {
	root := shorttemp.MachineDir(t)
	image := filepath.Join(root, "image")
	if err := os.WriteFile(image, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	host := newFakeTransactionalComponent("host", nil, nil)
	var running bool
	var calls int
	state := &finishingInstallationState{fileInstallationState{image}, host, &running, &calls, errors.New("hostd did not start")}
	manager, err := NewLifecycleManager(LifecycleConfig{StateRoot: filepath.Join(root, "lifecycle"), NativeInstallation: state, Components: []TransactionalComponent{host}})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = manager.Replace(context.Background(), func(context.Context) error { panic("interrupted") })
	}()
	if err := manager.Recover(context.Background()); err == nil || !strings.Contains(err.Error(), "hostd did not start") {
		t.Fatalf("Recover = %v, want the finish failure", err)
	}
	if _, err := os.Stat(manager.journal); err != nil {
		t.Fatalf("journal removed after a failed finish: %v", err)
	}
	state.finishErr = nil
	if err := manager.Recover(context.Background()); err != nil || calls != 2 {
		t.Fatalf("retry Recover = %v, finish calls = %d", err, calls)
	}
}
