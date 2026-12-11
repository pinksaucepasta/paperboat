package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// verifyNative (the stage default) must forward the release's platform,
// architecture and Authenticode mark to the native verifier and collapse any
// verifier refusal to ErrInvalidRelease: dropping the mark would silently
// skip the Windows signature check, and returning the raw error would break
// the caller's ErrInvalidRelease contract. The darwin and marked-windows
// cases run the real codesign/powershell.exe where the host has them; where
// the tool is absent the verifier still refuses, so the collapsed error is
// the same either way (the verifier's own parsing is tested in
// nativesignature with a fake runner).
func TestCovRootUpAVerifyNativeForwardsMarkAndCollapsesError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(path, []byte("unsigned candidate\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		platform string
		arch     string
		marked   bool
		wantErr  bool
	}{
		{"linux unmarked", "linux", "amd64", false, false},
		{"linux marked", "linux", "amd64", true, false},
		{"windows unmarked", "windows", "amd64", false, false},
		{"windows marked unsigned file", "windows", "amd64", true, true},
		{"darwin unsigned file", "darwin", "arm64", false, true},
		{"unsupported platform", "plan9", "amd64", false, true},
		{"unsupported architecture", "linux", "386", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			release := Release{Platform: tc.platform, Architecture: tc.arch, AuthenticodeSigned: tc.marked}
			err := verifyNative(ctx, path, release)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRelease) {
					t.Fatalf("verifyNative(%+v) = %v, want ErrInvalidRelease", release, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("verifyNative(%+v) = %v, want nil", release, err)
			}
		})
	}
}
