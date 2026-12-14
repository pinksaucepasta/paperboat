package redact

import (
	"os"
	"os/exec"
	"testing"
)

// The word lists are written by tools/error-words.py from the code. A stale list lets a word the programs now use be
// redacted, or keeps one they no longer have. The generator's --check regenerates both lists in memory and fails when
// a file differs; it needs git (ls-files), so a git archive without .git (tools/remote-test.sh) skips it.
func TestErrorWordListsMatchTheirGenerator(t *testing.T) {
	if _, err := os.Stat("../../.git"); err != nil {
		t.Skip("no .git in the tree: the word lists are checked in a git checkout (CI)")
	}
	python := "python3"
	if _, err := exec.LookPath(python); err != nil {
		python = "python"
	}
	cmd := exec.Command(python, "tools/error-words.py", "--check")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tools/error-words.py --check: %v\n%s", err, out)
	}
}
