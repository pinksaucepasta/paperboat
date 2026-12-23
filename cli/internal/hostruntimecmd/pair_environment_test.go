package hostruntimecmd

import (
	"errors"
	"testing"
)

// ENV that was not ready before the machine was online is asked once more; ENV that was ready is not asked again.
func TestPairEnvironmentIsAskedAgainOnlyAfterAFailure(t *testing.T) {
	notYet, locked := errors.New("not delivered yet"), errors.New("vault is locked")
	for _, tc := range []struct {
		early, again, want error
		asks               int
	}{{nil, locked, nil, 0}, {notYet, nil, nil, 1}, {notYet, locked, locked, 1}} {
		early, asks := make(chan error, 1), 0
		early <- tc.early
		if err := finishPairEnvironment(early, func() error { asks++; return tc.again }); err != tc.want || asks != tc.asks {
			t.Errorf("early=%v again=%v: result %v after %d more, want %v after %d", tc.early, tc.again, err, asks, tc.want, tc.asks)
		}
	}
}
