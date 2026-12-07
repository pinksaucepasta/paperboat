package main

import (
	"errors"
	"strings"
	"testing"
)

func TestUserStateIsRetainedWhenSystemPurgeIsNotConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name          string
		daemonStopped bool
		runtimePurged bool
	}{
		{name: "root purge failed", daemonStopped: true, runtimePurged: false},
		{name: "daemon stop unconfirmed", daemonStopped: false, runtimePurged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			purged := false
			err := removeUserStateAfterSystemPurge(tc.daemonStopped, tc.runtimePurged, func() error {
				purged = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "retained") {
				t.Fatalf("error = %v, want retained user state", err)
			}
			if purged {
				t.Fatal("user state was removed although system removal was not confirmed")
			}
		})
	}
}

func TestUserStateRemovalRunsOnlyAfterConfirmedSystemPurge(t *testing.T) {
	purged := false
	if err := removeUserStateAfterSystemPurge(true, true, func() error { purged = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !purged {
		t.Fatal("confirmed system removal did not reach user state removal")
	}
	wantErr := errors.New("keyring unavailable")
	if err := removeUserStateAfterSystemPurge(true, true, func() error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("user state error = %v, want %v", err, wantErr)
	}
}
