package rootupdate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// readFileTail returns only the last limit bytes of the log: a rollback records
// the failed candidate's newest output, not its first lines or the whole file.
func TestCovRootUpAReadFileTailKeepsOnlyLastBytes(t *testing.T) {
	dir := t.TempDir()
	content := make([]byte, 10000)
	for i := range content {
		content[i] = byte('A' + i%26)
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// Longer than the limit: exactly the last limit bytes, nothing earlier.
	got, err := readFileTail(write("long.log", content), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4096 || !bytes.Equal(got, content[len(content)-4096:]) {
		t.Fatalf("tail of a long file = %d bytes, want the last 4096 bytes", len(got))
	}

	// Shorter than the limit, and exactly the limit: the whole file.
	for name, data := range map[string][]byte{"short.log": []byte("short log\n"), "exact.log": content[:4096]} {
		got, err := readFileTail(write(name, data), 4096)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("%s: tail = %d bytes, want the whole %d-byte file", name, len(got), len(data))
		}
	}

	// Empty file: no bytes, no error.
	got, err = readFileTail(write("empty.log", nil), 4096)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty file: %d bytes, err = %v", len(got), err)
	}

	// Missing file: the caller names the unreadable output instead of recording
	// empty output as if the candidate had been silent.
	got, err = readFileTail(filepath.Join(dir, "missing.log"), 4096)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file err = %v, want ErrNotExist", err)
	}
	if got != nil {
		t.Fatalf("missing file tail = %d bytes, want nil", len(got))
	}
}
