package rootupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	// The binary's own directory (root-owned, checked by checkBinaryLocation), not the world-writable temp dir.
	command.Dir = filepath.Dir(path)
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

// versionCheckEnv passes only what a process needs to start; nothing of paperboatd's own environment. On Unix PATH
// is a fixed system one, not inherited.
func versionCheckEnv() []string {
	var env []string
	if runtime.GOOS != "windows" {
		env = append(env, "PATH=/usr/sbin:/usr/bin:/sbin:/bin")
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "SYSTEMROOT", "WINDIR", "TEMP", "TMP":
			env = append(env, entry)
		case "PATH":
			if runtime.GOOS == "windows" {
				env = append(env, entry)
			}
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
