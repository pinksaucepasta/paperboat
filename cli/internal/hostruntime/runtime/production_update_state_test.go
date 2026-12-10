//go:build darwin || linux || windows

package runtime

import (
	"context"
	"testing"
)

// The production host (production_unix.go) builds on Windows too, so its update state source must: b239186646 had
// adminUpdateState on Linux and macOS only, and GOOS=windows did not compile. A caller that has already ended gets an
// error at once on every platform, whether or not a paperboatd answers.
func TestAdminUpdateStateIsTheWorkersSourceOnEveryPlatform(t *testing.T) {
	var source updateStateSource = adminUpdateState{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := source.UpdateState(ctx); err == nil {
		t.Fatal("an ended caller got an update state")
	}
}
