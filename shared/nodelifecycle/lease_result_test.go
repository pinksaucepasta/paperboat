//go:build unix

package nodelifecycle

import (
	"context"
	"errors"
	"testing"
)

// Run hands LeaseResult what the control request did not report: a lease it could not apply, a refused mesh
// directory, or nil for an applied lease; a failed request is ControlFailure's.
func TestLeaseResultLeavesRequestFailuresToControlFailure(t *testing.T) {
	var got []error
	c := &Client{cfg: Config{LeaseResult: func(_ context.Context, err error) { got = append(got, err) }}}
	ctx := context.Background()
	c.reportLease(ctx, failure(nil, 503, false))
	if len(got) != 0 {
		t.Fatal("a failed control request was reported twice")
	}
	c.reportLease(ctx, ErrControl)
	mesh := errors.New("mesh directory refused")
	c.meshErr = mesh
	c.reportLease(ctx, nil)
	c.meshErr = nil
	c.reportLease(ctx, nil)
	if len(got) != 3 || got[0] != ErrControl || got[1] != mesh || got[2] != nil {
		t.Fatalf("lease results %v", got)
	}
}
