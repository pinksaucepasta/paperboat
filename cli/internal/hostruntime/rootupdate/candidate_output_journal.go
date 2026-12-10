//go:build !darwin && !windows

package rootupdate

import (
	"context"
	"os/exec"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// readCandidateOutput is the unit's last journal lines: paperboatd and its host child write to its stdout and stderr.
// --quiet drops journalctl's own "-- No entries --" and hint lines.
func readCandidateOutput(ctx context.Context) ([]byte, error) {
	tail := &tailBuffer{}
	command := exec.CommandContext(ctx, "journalctl", "--quiet", "--no-pager", "-o", "cat", "-n", strconv.Itoa(maxCandidateLines),
		"-u", service.PaperboatdSystemdUnit)
	command.Stdout = tail
	err := command.Run()
	return tail.data, err
}

// tailBuffer keeps the last maxCandidateRead bytes written to it.
type tailBuffer struct{ data []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > maxCandidateRead {
		b.data = append(b.data[:0], b.data[len(b.data)-maxCandidateRead:]...)
	}
	return len(p), nil
}
