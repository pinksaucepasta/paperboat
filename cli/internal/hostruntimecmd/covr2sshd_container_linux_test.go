//go:build linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// startContainerSSHD must never start a foreground sshd outside a container or where systemd runs, and must hand
// the host child the host-key directory only for the non-root (user-mode) target. Listening is stubbed true so
// prepareForegroundSSHD stops before creating /run/sshd or launching anything, root target included.
func TestCovR2SshdStartContainerSSHDGateAndEnv(t *testing.T) {
	base := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(base, t.TempDir()))
	userKeyDir := filepath.Join(base, "user", "sshd")
	for _, tc := range []struct {
		name      string
		container bool
		noSystemd bool
		euid      int
		want      map[string]string
	}{
		{name: "outside a container", container: false, noSystemd: true, euid: 1000},
		{name: "container with systemd", container: true, noSystemd: false, euid: 1000},
		{name: "container without systemd, user target", container: true, noSystemd: true, euid: 1000,
			want: map[string]string{usermode.SSHHostKeyEnv: userKeyDir}},
		{name: "container without systemd, root target", container: true, noSystemd: true, euid: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := stubForegroundSSHD(t, true, true, "ID=debian\n")
			previousNoSystemd, previousEUID := NoSystemd, sshdEUID
			t.Cleanup(func() {
				NoSystemd = previousNoSystemd
				sshdEUID = previousEUID
			})
			NoSystemd = func() bool { return tc.noSystemd }
			sshdEUID = func() int { return tc.euid }
			var stderr bytes.Buffer
			if got := startContainerSSHD(context.Background(), tc.container, &stderr); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("startContainerSSHD(container=%t, noSystemd=%t, euid=%d) = %v; want %v",
					tc.container, tc.noSystemd, tc.euid, got, tc.want)
			}
			if len(*ran) != 0 {
				t.Fatalf("ran %q; want nothing run", *ran)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q; want empty", stderr.String())
			}
		})
	}
}
