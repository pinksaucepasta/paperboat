package managedssh

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
)

// KnownHostsFiles are the files OpenSSH keeps a host's accepted keys in: the person's own UserKnownHostsFile, as their
// ssh says it, or its usual two when it does not answer. A file given on ssh's own command line is not seen.
func KnownHostsFiles(ctx context.Context, home, host string, port uint16) []string {
	usual := []string{filepath.Join(home, ".ssh", "known_hosts"), filepath.Join(home, ".ssh", "known_hosts2")}
	ssh, err := resolveOpenSSHExecutable("")
	if err != nil {
		return usual
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ssh, "-G", "-p", strconv.Itoa(int(port)), "--", host)
	processlaunch.ConfigureBackground(command)
	output, err := command.Output()
	if err != nil {
		return usual
	}
	for line := range strings.Lines(string(output)) {
		if value, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "userknownhostsfile "); ok {
			return existingFiles(value)
		}
	}
	return usual
}

// existingFiles divides ssh -G's list at its spaces. It writes a name with a space without quotes, so the longest name
// that is a file wins.
func existingFiles(list string) []string {
	var files []string
	words := strings.Split(list, " ")
	for len(words) > 0 {
		used := 1
		for n := len(words); n > 0; n-- {
			name := strings.Join(words[:n], " ")
			if info, err := os.Stat(name); filepath.IsAbs(name) && err == nil && info.Mode().IsRegular() {
				files, used = append(files, name), n
				break
			}
		}
		words = words[used:]
	}
	return files
}
