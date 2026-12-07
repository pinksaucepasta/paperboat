//go:build darwin || linux

package daemoncmd

import (
	"context"
	"errors"
	"testing"
)

func TestUpdateProbeUpdaterOwnerNamespace(t *testing.T) {
	for _, tc := range []struct {
		platform string
		socket   string
	}{
		{"darwin", "/Library/Application Support/Paperboat/run/paperboat-updated/control.sock"},
		{"linux", "/run/paperboat-updated/control.sock"},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			version, err := updateProbeUpdaterVersion(context.Background(), tc.platform, func(_ context.Context, socket string) (string, error) {
				if socket != tc.socket {
					t.Fatalf("probe contacted %q, want %q", socket, tc.socket)
				}
				return "2026.09.30.11", nil
			})
			if err != nil || version != "2026.09.30.11" {
				t.Fatalf("version=%q err=%v", version, err)
			}
		})
	}
}

func TestUpdateProbeUpdaterFailuresPropagate(t *testing.T) {
	failure := errors.New("updater unavailable")
	if version, err := updateProbeUpdaterVersion(context.Background(), "darwin", func(context.Context, string) (string, error) {
		return "", failure
	}); version != "" || !errors.Is(err, failure) {
		t.Fatalf("missing updater was concealed: version=%q err=%v", version, err)
	}
	if _, err := updateProbeUpdaterVersion(context.Background(), "freebsd", func(context.Context, string) (string, error) {
		t.Fatal("unsupported platform contacted updater")
		return "", nil
	}); err == nil {
		t.Fatal("unsupported platform accepted")
	}
}
