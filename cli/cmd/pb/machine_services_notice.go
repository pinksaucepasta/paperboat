package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// machineServicesNotice is the daemon's last service-limit refusal (runtime.MachineServicesNoticeFile), or ""
// when the server shares this machine's services or the daemon left no notice.
func machineServicesNotice(stateRoot string) string {
	path := filepath.Join(stateRoot, "runtime", runtime.MachineServicesNoticeFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512 {
		return ""
	}
	data, err := os.ReadFile(path)
	line := strings.TrimSpace(string(data))
	if err != nil || !utf8.ValidString(line) || strings.ContainsAny(line, "\r\n\x1b") {
		return ""
	}
	return line
}

// writeMachineServicesNotice prints the notice as one warning line (pb status, pb doctor).
func writeMachineServicesNotice(out io.Writer) {
	root, _, err := runtimeStateRoot()
	if err != nil {
		return
	}
	if notice := machineServicesNotice(root); notice != "" {
		cliout.Warning(out, notice)
	}
}
