package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Signed out, every command's --json refusal is authentication_required with the sign-in step (G-54).
func TestSignedOutJSONRefusalIsAuthenticationRequired(t *testing.T) {
	for _, command := range [][]string{
		{"machine", "list"},
		{"machine", "rename", "target", "other"},
		{"session", "list"},
		{"inbox", "path"},
		{"inbox", "set", os.TempDir()},
		{"config", "sync", "validate"},
		{"config", "sync", "apply", "--yes"},
	} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			_, configPath := localDaemonReadinessTestConfig(t, false)
			isolateCommandCredentialLocation(t, t.TempDir()) // xdg caches its config home at start
			var stdout, stderr bytes.Buffer
			if command[0] == "config" {
				// the review commands read the machine's source file first
				if code := run(t.Context(), []string{"--config", configPath, "--no-customization", "config", "sync", "init"}, &stdout, &stderr); code != 0 {
					t.Fatalf("config sync init code=%d stderr=%q", code, stderr.String())
				}
				stdout.Reset()
				stderr.Reset()
			}
			code := run(t.Context(), append([]string{"--config", configPath, "--no-customization", "--json"}, command...), &stdout, &stderr)
			var document struct {
				OK    bool `json:"ok"`
				Error struct {
					Code     string `json:"code"`
					Category string `json:"category"`
					Message  string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
				t.Fatalf("code=%d stdout=%q stderr=%q: %v", code, stdout.String(), stderr.String(), err)
			}
			if code == 0 || document.OK || document.Error.Code != "authentication_required" || document.Error.Category != "authentication" || !strings.Contains(document.Error.Message, "`pb login`") {
				t.Fatalf("code=%d error=%+v", code, document.Error)
			}
		})
	}
}
