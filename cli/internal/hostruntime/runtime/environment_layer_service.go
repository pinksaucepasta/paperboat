//go:build darwin || linux || windows

package runtime

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// layerEnvironmentService owns only host recipient custody and ciphertext
// delivery. Account passwords and personal/team keys never enter this service.
type layerEnvironmentService struct {
	layerRegistered bool
	layerRecipient  api.VaultLayerRecipient
	layerMu         sync.Mutex
	layers          *envinject.LayerStore
	mu              sync.RWMutex
	stateRoot       string
	base            *url.URL
	transport       http.RoundTripper
	registration    runtimeidentity.Registration
	// Helper identity authorizes key registration and launch-context reads.
	credentials managedSSHIdentitySource
	// Runtime observations require the installation machine-control identity.
	observationCredentials managedSSHIdentitySource
	run                    context.Context // the started service's lifetime; nil before Start
	reports                sync.WaitGroup  // layer reports being sent after their launch, and forgetAfterMoves
	reportQueued           atomic.Bool     // a report waits for flushMu and has not read what to send
	flushMu                sync.Mutex      // one flush of saved layer reports at a time
	cancel                 context.CancelFunc
	done                   chan struct{}
	refresh                chan struct{} // one key registration at a time; a launch gives up on it with its context
	closed                 bool
	lookupMu               sync.Mutex
	lookups                map[envinject.LaunchContext]*layerLookup // in-flight layer-context requests
	lookupOrder            uint64                                   // of the last lookup sent
	lastLayers             map[envinject.LaunchContext]layerAnswer  // Paperboat's last answer, per launch context
	// events says when this machine changed workspace; nil before pairing is done. An answer from before that is not used.
	events      *machineevents.Hub
	moved       *machineevents.Subscription
	restore     sync.Once  // of lastLayers from the disk
	saveMu      sync.Mutex // one write of the kept answers at a time
	savedLayers []byte     // what the file holds
}

func newLayerEnvironmentService(stateRoot string, base *url.URL, transport http.RoundTripper, registration runtimeidentity.Registration, credentials, observationCredentials managedSSHIdentitySource) *layerEnvironmentService {
	return &layerEnvironmentService{stateRoot: stateRoot, base: base, transport: transport, registration: registration, credentials: credentials, observationCredentials: observationCredentials, done: make(chan struct{}), refresh: make(chan struct{}, 1)}
}

// watchMoves is called before Start.
func (s *layerEnvironmentService) watchMoves(events *machineevents.Hub) {
	s.events, s.moved = events, events.Subscribe(machineevents.TopicRecipe)
}

// moves is a number that changes when this machine changes workspace.
func (s *layerEnvironmentService) moves() int64 {
	if s.events == nil {
		return 0
	}
	return s.events.Generation(machineevents.TopicRecipe)
}

const forgetRetry = 30 * time.Second

// forgetAfterMoves drops what this machine holds of the workspace it left: the answers, in memory and on disk, and their
// sealed values. What it may still read is fetched again by the next launch.
func (s *layerEnvironmentService) forgetAfterMoves(ctx context.Context) {
	forgotten := int64(0)
	for {
		if moves := s.moves(); moves != forgotten {
			s.restoreAnswers(ctx)
			s.lookupMu.Lock()
			maps.DeleteFunc(s.lastLayers, func(_ envinject.LaunchContext, last layerAnswer) bool { return !last.current(moves) })
			s.lookupMu.Unlock()
			s.saveAnswers()
			if err := s.forgetRecords(ctx); err != nil {
				if ctx.Err() == nil {
					errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "environment_observation", "reconciliation", "internal_failure", err)
				}
				if !s.moved.Retry(ctx, forgetRetry) {
					return
				}
				continue
			}
			forgotten = moves
		}
		select {
		case <-ctx.Done():
			return
		case <-s.moved.Changed():
		}
	}
}

func (s *layerEnvironmentService) forgetRecords(ctx context.Context) error {
	if err := s.registerLayerRecipient(ctx); err != nil {
		return err
	}
	s.layerMu.Lock()
	defer s.layerMu.Unlock()
	if err := s.openLayers(); err != nil {
		return err
	}
	return s.layers.ForgetRecords(ctx)
}

func (s *layerEnvironmentService) Start(ctx context.Context) error {
	if ctx == nil || s == nil || s.credentials == nil || s.observationCredentials == nil {
		return ErrProductionInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Startup context cancellation must not stop accepted host-owned custody.
	// Shutdown owns cancellation and waits for the registration loop.
	run, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.cancel != nil || s.closed {
		s.mu.Unlock()
		cancel()
		return ErrProductionInvalid
	}
	s.run, s.cancel = run, cancel
	if s.moved != nil {
		s.reports.Go(func() { defer safego.Report(); s.forgetAfterMoves(run) })
	}
	s.mu.Unlock()
	go func() {
		defer close(s.done)
		if s.isClosed() {
			return
		}
		for {
			// Registration is safe to retry with the installation's exact existing key.
			// Once attached, normal heartbeat owns delivery; no second polling loop.
			if err := s.registerLayerRecipient(run); err == nil {
				return
			}
			if !waitEnvironmentBootstrap(run, 30*time.Second) {
				return
			}
		}
	}()
	return nil
}
func (s *layerEnvironmentService) Shutdown(ctx context.Context) error {
	if ctx == nil || s == nil {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	if s.cancel == nil {
		s.mu.Unlock()
		return ErrProductionInvalid
	}
	s.closed = true
	cancel := s.cancel
	s.mu.Unlock()
	// Cancel before waiting for the service lock. An in-flight Bind may hold the
	// read side of this lock while it is using the service run context; canceling
	// first lets that operation stop instead of making custody cleanup wait on it.
	cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
	}
	// Their context has ended; what they did not deliver stays saved.
	reported := make(chan struct{})
	go func() { s.reports.Wait(); close(reported) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-reported:
	}
	return nil
}
func (s *layerEnvironmentService) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}
func (s *layerEnvironmentService) EnvironmentForLaunch(ctx context.Context) ([]string, error) {
	return s.layerEnvironmentForLaunch(ctx)
}

func (s *layerEnvironmentService) Environment() ([]string, error) { return nil, envinject.ErrNotReady }
