//go:build darwin || linux

package hostinstall

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// macOS sun_path holds 104 bytes including the terminating NUL (Linux 108); a
// longer socket path fails bind with EINVAL. a test Mac: the per-generation carrier
// control socket was 115 bytes, so the first carrier never became ready.
const darwinSunPath = 104

func TestEveryGenerationSocketFitsDarwinSunPath(t *testing.T) {
	generation := strings.Repeat("f", 32)
	for _, platform := range []string{"darwin", "linux"} {
		layout, err := service.DefaultLayout(platform)
		if err != nil {
			t.Fatal(err)
		}
		hostd := layout.HostdSocket
		for name, path := range map[string]string{
			"hostd lifecycle":        hostd,
			"carrier control":        carrierControlEndpoint(hostd, generation),
			"hostd handover":         hostdproto.HandoverPath(hostd),
			"worker private (pid 7)": hostd + ".4194304.workloads",
			"updater control":        layout.UpdaterSocket,
		} {
			if len(path) >= darwinSunPath {
				t.Errorf("%s %s socket is %d bytes, over sun_path: %s", platform, name, len(path), path)
			}
		}
	}
}
