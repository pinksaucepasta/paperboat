package rootupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const versionCheckTimeout = 15 * time.Second

// checkStagedVersion runs the staged, already verified binary's `pb --version --json` and requires it to report
// want: a binary that cannot even start is never swapped in.
func checkStagedVersion(ctx context.Context, path, want string) error {
	ctx, cancel := context.WithTimeout(ctx, versionCheckTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, "--version", "--json")
	command.Env = versionCheckEnv()
	command.Dir = os.TempDir()
	var stdout limitedBuffer
	command.Stdout = &stdout
	if err := command.Run(); err != nil {
		return fmt.Errorf("the downloaded version did not start: %w", err)
	}
	var answer struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.buf.Bytes()), &answer); err != nil || answer.Version != want {
		return fmt.Errorf("the downloaded binary reports version %q, not %s", answer.Version, want)
	}
	return nil
}

// versionCheckEnv passes only what a process needs to start; nothing of paperboatd's own environment.
func versionCheckEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR":
			env = append(env, entry)
		}
	}
	return env
}

type limitedBuffer struct{ buf bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := 4<<10 - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}
