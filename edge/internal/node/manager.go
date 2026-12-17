package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
)

var ErrUnknown = errors.New("node manager has no state or control sink")

// Manager reports this node's lifecycle phase to the control plane.
type Manager struct{ state *State }

func NewManager(state *State) (*Manager, error) {
	if state == nil {
		return nil, ErrUnknown
	}
	return &Manager{state: state}, nil
}

// Readied is closed when the node first becomes ready.
func (m *Manager) Readied() <-chan struct{} { return m.state.Readied() }

func (m *Manager) Observation(nodeID, processEpoch string, at time.Time) control.NodeObservation {
	phase := m.state.Snapshot().Phase
	return control.NodeObservation{NodeID: nodeID, ProcessEpoch: processEpoch, Ready: phase == Ready, Draining: phase == Draining, At: at}
}

func (m *Manager) RegisterAndHeartbeat(ctx context.Context, sink control.NodeSink, registration control.NodeRegistration, at time.Time) (control.NodeAnswer, error) {
	if sink == nil {
		return control.NodeAnswer{}, ErrUnknown
	}
	if err := registration.Validate(); err != nil {
		return control.NodeAnswer{}, fmt.Errorf("node registration: %w", err)
	}
	if err := sink.RegisterNode(ctx, registration); err != nil {
		return control.NodeAnswer{}, err
	}
	return sink.Heartbeat(ctx, m.Observation(registration.NodeID, registration.ProcessEpoch, at))
}
