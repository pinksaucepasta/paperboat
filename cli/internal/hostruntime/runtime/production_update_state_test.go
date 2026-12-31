//go:build darwin || linux || windows

package runtime

import (
	"context"
	"testing"
)

// The production host's update state source builds on every platform, and a caller that has already
// ended gets an error at once whether or not a paperboatd answers.
func TestAdminUpdateStateIsTheWorkersSourceOnEveryPlatform(t *testing.T) {
	var source updateStateSource = adminUpdateState{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := source.UpdateState(ctx); err == nil {
		t.Fatal("an ended caller got an update state")
	}
}
