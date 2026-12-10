package rootupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
)

const versionCheckTimeout = 15 * time.Second

// readStagedVersion runs the staged, already verified binary's `pb --version --json` and returns the version it
// reports: a binary that cannot even start is never swapped in.
func readStagedVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionCheckTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, path, "--version", "--json")
	processlaunch.ConfigureBackground(command)
	command.Env = versionCheckEnv()
	// The binary's own directory (root-owned, checked by checkBinaryLocation), not the world-writable temp dir.
	command.Dir = filepath.Dir(path)
	var stdout limitedBuffer
	command.Stdout = &stdout
	// A descendant that keeps stdout open must not hold the update lock past the timeout.
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("the staged binary did not start: %w", err)
	}
	return parseVersionAnswer(stdout.buf.Bytes())
}

// parseVersionAnswer reads pb's `--version --json` envelope: {"schema_version":"1.0","ok":true,"data":{"command":"pb","version":…}}.
func parseVersionAnswer(output []byte) (string, error) {
	var answer struct {
		SchemaVersion string `json:"schema_version"`
		OK            bool   `json:"ok"`
		Data          struct {
			Command string `json:"command"`
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &answer); err != nil {
		return "", fmt.Errorf("the staged binary did not report its version: %w", err)
	}
	if answer.SchemaVersion != "1.0" || !answer.OK || answer.Data.Command != "pb" || !validLabel(answer.Data.Version) {
		return "", errors.New("the staged binary did not report its version as pb does")
	}
	return answer.Data.Version, nil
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
