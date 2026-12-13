//go:build windows

package localapi

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// A test binary with the local root set never resolves the installed daemon's state, DNS file or pipe.
func TestTestLocalRootMovesStateDNSAndPipeAwayFromTheInstalledDaemon(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "")
	real, err := CurrentPaths(0)
	if err != nil {
		t.Fatal(err)
	}
	realDNS := DNSFile()
	root := filepath.Clean(t.TempDir())
	t.Setenv(localtestroot.EnvName, root)
	isolated, err := CurrentPaths(0)
	if err != nil {
		t.Fatal(err)
	}
	if isolated.StateRoot != filepath.Join(root, "Paperboat", "state") || isolated.StateRoot == real.StateRoot {
		t.Fatalf("state root=%q real=%q", isolated.StateRoot, real.StateRoot)
	}
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if work := statedir.WorkPipe(user.User.Sid.String()); real.SocketPath != work || !strings.HasPrefix(isolated.SocketPath, work+"-test-") {
		t.Fatalf("pipe=%q real=%q", isolated.SocketPath, real.SocketPath)
	}
	if dns := DNSFile(); dns == realDNS || !strings.HasPrefix(dns, root) {
		t.Fatalf("dns=%q real=%q", dns, realDNS)
	}
	t.Setenv(localtestroot.EnvName, "relative")
	if relative, err := CurrentPaths(0); err != nil || relative != real {
		t.Fatalf("a relative root was honored: %+v %v", relative, err)
	}
}
