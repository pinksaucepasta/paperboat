// Package testedge is a test double of the control plane's edge-facing API: Fake keeps nodes, routes
// and usage reports in memory and Handler serves them over HTTP behind a bearer
// credential. It is used only by tests.
package testedge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
)

var (
	ErrOperationConflict = errors.New("fake control operation conflict")
	ErrInvalid           = errors.New("fake control request invalid")
)

type Fake struct {
	mu            sync.Mutex
	operations    map[string]fakeOperation
	maximum       map[usage.Key]uint64
	nodes         map[string]control.NodeObservation
	registrations map[string]control.NodeRegistration
	routes        map[string]control.RouteAssignment
}

type fakeOperation struct {
	hash  [sha256.Size]byte
	delta uint64
}

func New() *Fake {
	return &Fake{operations: map[string]fakeOperation{}, maximum: map[usage.Key]uint64{}, nodes: map[string]control.NodeObservation{}, registrations: map[string]control.NodeRegistration{}, routes: map[string]control.RouteAssignment{}}
}

func (f *Fake) ReportUsage(_ context.Context, report control.UsageReport) (control.UsageResult, error) {
	if report.OperationID == "" || report.Key.Node == "" || report.Key.Epoch == "" || report.Key.Environment == "" || report.Key.Route == "" || report.Key.Revision == 0 || (report.Key.Direction != "ingress" && report.Key.Direction != "egress") || report.Interval[0].IsZero() || report.Interval[1].Before(report.Interval[0]) {
		return control.UsageResult{}, ErrInvalid
	}
	canonical, _ := json.Marshal(report)
	hash := sha256.Sum256(canonical)
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous, ok := f.operations[report.OperationID]; ok {
		if previous.hash != hash {
			return control.UsageResult{}, ErrOperationConflict
		}
		return control.UsageResult{Disposition: "accounted", Delta: previous.delta}, nil
	}
	previous := f.maximum[report.Key]
	delta := uint64(0)
	if report.Bytes > previous {
		delta = report.Bytes - previous
		f.maximum[report.Key] = report.Bytes
	}
	f.operations[report.OperationID] = fakeOperation{hash: hash, delta: delta}
	return control.UsageResult{Disposition: "accounted", Delta: delta}, nil
}

func (f *Fake) RegisterNode(_ context.Context, registration control.NodeRegistration) error {
	if err := registration.Validate(); err != nil {
		return errors.Join(errors.New("invalid node registration"), err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[registration.NodeID] = control.NodeObservation{NodeID: registration.NodeID, ProcessEpoch: registration.ProcessEpoch}
	f.registrations[registration.NodeID] = registration
	return nil
}

func (f *Fake) Heartbeat(_ context.Context, observation control.NodeObservation) (control.NodeAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	registration, ok := f.registrations[observation.NodeID]
	if !ok || observation.ProcessEpoch == "" || observation.ProcessEpoch != registration.ProcessEpoch {
		return control.NodeAnswer{}, errors.New("node is not registered")
	}
	if observation.At.IsZero() {
		observation.At = time.Now()
	}
	f.nodes[observation.NodeID] = observation
	return control.NodeAnswer{}, nil
}

func (f *Fake) Node(nodeID string) (control.NodeObservation, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.nodes[nodeID]
	return node, ok
}

func (f *Fake) Registration(nodeID string) (control.NodeRegistration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.registrations[nodeID]
	return value, ok
}

func (f *Fake) SetRoute(assignment control.RouteAssignment) error {
	if assignment.RouteID == "" || assignment.Revision == 0 || assignment.Environment == "" || assignment.Generation == 0 || assignment.NodeID == "" {
		return ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if current, ok := f.routes[assignment.RouteID]; ok && assignment.Revision < current.Revision {
		return ErrOperationConflict
	}
	f.routes[assignment.RouteID] = assignment
	return nil
}

func (f *Fake) Route(routeID string) (control.RouteAssignment, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.routes[routeID]
	return value, ok
}

func (f *Fake) DesiredRoutes(_ context.Context, nodeID string) ([]control.RouteAssignment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := make([]control.RouteAssignment, 0, len(f.routes))
	for _, route := range f.routes {
		if route.NodeID == nodeID {
			result = append(result, route)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].RouteID < result[j].RouteID })
	return result, nil
}
