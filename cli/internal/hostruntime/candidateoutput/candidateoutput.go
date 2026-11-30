// Package candidateoutput keeps the last lines a failed candidate hostd wrote, for the activation failure record.
package candidateoutput

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// The last lines a failed candidate hostd wrote, kept by the rollback so the activation failure names its cause
// (G-25: a candidate died 2 s after it started and nothing recorded why).
const (
	candidateOutputFile     = "candidate-output.log"
	maxCandidateOutputBytes = 4096
	maxCandidateOutputLines = 40
)

// Tail bounds raw service output to its last lines, printable text only.
func Tail(raw []byte) string {
	if len(raw) > 4*maxCandidateOutputBytes {
		raw = raw[len(raw)-4*maxCandidateOutputBytes:]
	}
	text := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (unicode.IsPrint(r) && r != unicode.ReplacementChar) {
			return r
		}
		return -1
	}, string(raw))
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > maxCandidateOutputLines {
		lines = lines[len(lines)-maxCandidateOutputLines:]
	}
	text = strings.Join(lines, "\n")
	for len(text) > maxCandidateOutputBytes {
		cut := strings.IndexByte(text, '\n')
		if cut < 0 || cut+1 >= len(text) {
			text = text[len(text)-maxCandidateOutputBytes:]
			break
		}
		text = text[cut+1:]
	}
	return text
}

// Record keeps a failed candidate's output tail beside the update state (root-only).
func Record(stateRoot string, raw []byte) error {
	if stateRoot == "" {
		return errors.New("update state root is unknown")
	}
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(stateRoot, candidateOutputFile), []byte(Tail(raw)), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// Read reads the recorded tail, bounded; empty when none was recorded.
func Read(stateRoot string) string {
	if stateRoot == "" {
		return ""
	}
	file, err := os.Open(filepath.Join(stateRoot, candidateOutputFile))
	if err != nil {
		return ""
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 2*maxCandidateOutputBytes))
	if err != nil {
		return ""
	}
	return Tail(bytes.TrimSpace(body))
}

// ReadFileTail returns at most the last limit bytes of a file.
func ReadFileTail(path string, limit int64) ([]byte, error) {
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
