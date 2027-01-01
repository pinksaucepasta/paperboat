package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

func TestRequireInstalled(t *testing.T) {
	testSentinel := errors.New("cov installed read failure")
	for _, tc := range []struct {
		name      string
		installed bool
		err       error
		want      error // nil means requireInstalled must return nil
	}{
		{"installed", true, nil, nil},
		{"not installed", false, nil, localdaemon.ErrServiceNotInstalled},
		{"read error while installed", true, testSentinel, testSentinel},
		{"read error while not installed is not masked", false, testSentinel, testSentinel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := serviceInstalled
			t.Cleanup(func() { serviceInstalled = previous })
			serviceInstalled = func() (bool, error) { return tc.installed, tc.err }

			got := requireInstalled()
			if tc.want == nil {
				if got != nil {
					t.Fatalf("requireInstalled() = %v, want nil", got)
				}
				return
			}
			if !errors.Is(got, tc.want) {
				t.Fatalf("requireInstalled() = %v, want %v", got, tc.want)
			}
			if tc.want == testSentinel && errors.Is(got, localdaemon.ErrServiceNotInstalled) {
				t.Fatalf("requireInstalled() masked the read error as not-installed: %v", got)
			}
		})
	}
}
