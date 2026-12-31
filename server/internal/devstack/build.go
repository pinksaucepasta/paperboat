package devstack

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Build builds the program pkg of module in the checkout at root as output; environment adds to this process's.
func Build(ctx context.Context, root, module, pkg, output, ldflags string, environment ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// No VCS stamp: a program changes only when its code does.
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", output, pkg)
	cmd.Dir, cmd.Env = filepath.Join(root, module), append(append(os.Environ(), "CGO_ENABLED=0"), environment...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s in %s: %w\n%s", pkg, module, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// PBFlags are the linker flags of a pb of version that belongs to the server at url.
func PBFlags(version, commit, url string) string {
	const p = "github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	return fmt.Sprintf("-X %[1]s.Version=%[2]s -X %[1]s.Commit=%[3]s -X %[1]s.ProtocolVersion=1 -X %[1]s.DefaultServerURL=%[4]s -X %[1]s.DefaultReleaseURL=%[4]s", p, version, commit, url)
}
