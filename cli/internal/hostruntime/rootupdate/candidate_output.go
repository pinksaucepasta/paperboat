package rootupdate

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/redact"
)

// A rollback keeps the failed version's last output in last.json, so `pb update status` and support can say why it
// failed (G-25: a candidate died 2 s after it started and nothing recorded why). Every local account reads last.json
// (OpUpdateState), so each line is reduced by redact.ErrorText: no credentials, home paths, names or quoted values.
const (
	maxCandidateRead     = 16 << 10 // raw output read from the log or journal
	maxCandidateOutput   = 4 << 10  // recorded, after redaction
	maxCandidateLines    = 40
	candidateReadTimeout = 5 * time.Second
)

// candidateOutput reads the running (failed) version's recent raw output: candidate_output_<os>.go. Tests replace it.
var candidateOutput = readCandidateOutput

// candidateTail is raw's last lines, each redacted, at most maxCandidateLines lines and maxCandidateOutput bytes.
func candidateTail(raw []byte) string {
	if len(raw) > maxCandidateRead {
		raw = raw[len(raw)-maxCandidateRead:] // the cut first line is part of a word, which redaction replaces
	}
	lines := strings.Split(string(raw), "\n")
	var kept []string
	size := 0
	for i := len(lines) - 1; i >= 0 && len(kept) < maxCandidateLines; i-- {
		line := redact.ErrorText(lines[i])
		if line == "" {
			continue
		}
		if size+len(line)+1 > maxCandidateOutput {
			break
		}
		size += len(line) + 1
		kept = append(kept, line)
	}
	slices.Reverse(kept)
	return strings.Join(kept, "\n")
}

// failedVersionOutput is the output a rollback records. It never fails the rollback: an unreadable output is named.
func failedVersionOutput(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, candidateReadTimeout)
	defer cancel()
	raw, err := candidateOutput(ctx)
	if output := candidateTail(raw); output != "" || err == nil {
		return output
	}
	return "(its output could not be read: " + redact.ErrorText(err.Error()) + ")"
}

// readFileTail is the last limit bytes of a root-only log file.
func readFileTail(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if offset := info.Size() - limit; offset > 0 {
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(file, limit))
}
