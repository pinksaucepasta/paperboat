//go:build !windows

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type refusingLaunchd struct{}

func (refusingLaunchd) Run(_ context.Context, _ string, args ...string) error {
	switch args[0] {
	case "bootstrap":
		return &CommandError{Tool: "launchctl", Output: "Bootstrap failed: 5: Input/output error", Cause: errors.New("exit status 5")}
	case "print":
		return errors.New("Could not find service")
	}
	return nil
}

// A persistently refused bootstrap must not be retried for the whole budget and reported as a deadline; it must
// return launchd's refusal once the bootout race bound has passed.
func TestLaunchdPersistentBootstrapRefusalIsReturnedNotTimedOut(t *testing.T) {
	old := launchdBootstrapRefusalBound
	t.Cleanup(func() { launchdBootstrapRefusalBound = old })
	launchdBootstrapRefusalBound = 1200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	began := time.Now()
	err := LaunchdController{Runner: refusingLaunchd{}, UID: 0, Label: DaemonLabel}.startJob(ctx, "/Library/LaunchDaemons/"+DaemonLabel+".plist", true, true)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Bootstrap failed: 5") || time.Since(began) > 5*time.Second {
		t.Fatalf("err=%v after %s", err, time.Since(began))
	}
}
