//go:build windows

package availability

import (
	"context"
	"errors"
	"time"
)

// The Windows host-service pipe is deleted (P6): keep-awake is applied by paperboatd (supervisor.Platform.KeepAwake).
// TODO(l9-p2): the host child must hand the resolved policy to paperboatd over the admin pipe (an admin op P2/P4
// define); until then Apply reports that the request did not reach paperboatd.
var errKeepAwakeMoved = errors.New("keep-awake is applied by the Paperboat service; the host child has no route to it yet")

func NewHostClient(socketPath string, timeout time.Duration) (*HostClient, error) {
	if timeout <= 0 {
		return nil, ErrInvalid
	}
	return &HostClient{socketPath: socketPath, timeout: timeout}, nil
}

func (c *HostClient) Apply(ctx context.Context, policy Resolution) (Observation, error) {
	if policy.Schema != PolicySchemaV1 || !validMode(policy.Mode) || policy.Version < 0 {
		return Observation{}, ErrInvalid
	}
	return Observation{}, localFailure(errKeepAwakeMoved)
}
