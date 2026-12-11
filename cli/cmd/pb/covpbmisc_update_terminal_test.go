package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCovPbMiscUpdateInputIsTerminalNonTerminal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input func(t *testing.T) io.Reader
	}{
		{"strings reader is not an os.File", func(t *testing.T) io.Reader {
			return strings.NewReader("y\n")
		}},
		{"pipe is an os.File but not a terminal", func(t *testing.T) io.Reader {
			readEnd, writeEnd, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = readEnd.Close()
				_ = writeEnd.Close()
			})
			return readEnd
		}},
		{"regular file is an os.File but not a terminal", func(t *testing.T) io.Reader {
			path := filepath.Join(t.TempDir(), "cov-input")
			if err := os.WriteFile(path, []byte("y\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = file.Close() })
			return file
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := &cobra.Command{Use: "uninstall"}
			command.SetIn(tc.input(t))
			if updateInputIsTerminal(command) {
				t.Errorf("%s counted as a terminal; scripted uninstall would prompt instead of refusing", tc.name)
			}
		})
	}
}
