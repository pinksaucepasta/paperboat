package runtime

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	_ "github.com/pinksaucepasta/paperboat/edge/internal/reportcause"
	"github.com/pinksaucepasta/paperboat/shared/reporting"

	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
)

type Component interface {
	Start(context.Context) error
	Shutdown(context.Context) error
}

type Service struct {
	Reporter   *reporting.Reporter
	Handover   Handover
	cfg        config.Config
	node       *node.State
	components []Component

	mu       sync.Mutex
	started  []Component
	listener net.Listener
	health   *http.Server
	closed   bool
	listen   func(network, address string) (net.Listener, error)
	done     chan error
	stop     chan struct{}
	handler  http.Handler
}

func New(cfg config.Config, state *node.State, components ...Component) *Service {
	return &Service{cfg: cfg, node: state, components: components, listen: handover.Listen, done: make(chan error, 1), stop: make(chan struct{}), handler: state.HealthHandler()}
}

func (s *Service) SetHealthHandler(handler http.Handler) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if handler == nil || s.listener != nil || s.closed {
		return errors.New("health handler cannot be changed")
	}
	s.handler = handler
	return nil
}

func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		return ErrProcessInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil || s.closed {
		return errors.New("service cannot be started")
	}
	listener, err := s.listen("tcp", s.cfg.HealthAddress)
	if err != nil {
		return fmt.Errorf("open health listener: %w", err)
	}
	s.listener = listener
	s.health = &http.Server{
		Handler:           httpDiagnosticHandler(ctx, "health", s.Reporter, s.handler),
		ErrorLog:          httpDiagnosticLogger(ctx, s.Reporter),
		ReadHeaderTimeout: 2 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	go func() {
		defer safego.Report()
		if err := s.health.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case s.done <- err:
			default:
			}
		}
	}()
	for _, component := range s.components {
		if err := component.Start(ctx); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
			defer cancel()
			cleanupErr := s.shutdownLocked(cleanupCtx)
			return errors.Join(componentStartError(component, err), cleanupErr)
		}
		s.started = append(s.started, component)
		if source, ok := component.(interface{ Done() <-chan error }); ok {
			go func() {
				defer safego.Report()
				var err error
				select {
				case err = <-source.Done():
				case <-s.stop:
					return
				}
				select {
				case s.done <- err:
				default:
				}
			}()
		}
	}
	if !s.node.MarkReady() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()
		return errors.Join(errors.New("node refused ready transition"), s.shutdownLocked(cleanupCtx))
	}
	return nil
}

// Handover is what an install handover needs from an edge process; the edge assembly sets it.
type Handover struct {
	// Epoch is this process's epoch, which a replacement inherits.
	Epoch string
	// Drain stops intake gracefully and drains the carriers until deadline (Assembly.Drain).
	Drain func(ctx context.Context, deadline time.Time)
	// MoveTerminals makes every end of a browser terminal a "moved" once the replacement serves, and moves the ones
	// still open after the grace (BrowserTerminalHub.HandOver).
	MoveTerminals func(grace time.Duration)
	// SetSilent turns this process's node state reports off or on (control.HTTPClient.SetSilent).
	SetSilent func(bool)
	// ReleaseMesh hands the forward mesh to the replacement once it serves: no new link from this process, whose open
	// links keep forwarding until it exits (forward.Mesh.Release; nil: the node does not forward).
	ReleaseMesh func()
	// Warm is closed once this process has applied its first admissions (runtime and endpoint pulls) and its first
	// ingress decisions.
	Warm <-chan struct{}
	// ExportCertificates pauses this process's certificate pulls and returns its TLS certificates as opaque records for the
	// replacement (tlscert.Registry.ExportEncoded). PauseCertificates keeps the replacement from pulling;
	// ResumeCertificates lets the process that serves in the end pull again (CertificateDistributionWorker.Pause).
	// ImportCertificates stages the ones a serving process handed
	// over, before this process starts (tlscert.Registry.ImportEncoded).
	ExportCertificates func() ([][]byte, error)
	PauseCertificates  func()
	ResumeCertificates func()
	ImportCertificates func(ctx context.Context, records [][]byte) tlscert.ImportReport
}

// AllClosed returns a channel that closes once every given channel is closed.
func AllClosed(channels ...<-chan struct{}) <-chan struct{} {
	all := make(chan struct{})
	go func() {
		for _, channel := range channels {
			<-channel
		}
		close(all)
	}()
	return all
}

func (s *Service) Done() <-chan error { return s.done }

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shutdownLocked(ctx)
}

func (s *Service) shutdownLocked(ctx context.Context) error {
	if s.closed {
		return nil
	}
	s.closed = true
	close(s.stop)
	s.node.BeginDrain(deadline(ctx))
	var errs []error
	for i := len(s.started) - 1; i >= 0; i-- {
		if err := s.started[i].Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("shutdown component: %w", err))
		}
	}
	s.started = nil
	if s.health != nil {
		if err := s.health.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("shutdown health server: %w", err))
		}
	}
	s.node.MarkStopped()
	return errors.Join(errs...)
}

func deadline(ctx context.Context) time.Time {
	if value, ok := ctx.Deadline(); ok {
		return value
	}
	return time.Now()
}
