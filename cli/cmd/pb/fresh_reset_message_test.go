package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreshResetNamesAnUncleanEnrollmentTokenFilePath(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	clean := freshResetTokenFile(t)
	unclean := filepath.Dir(clean) + "//" + filepath.Base(clean)
	command := freshEnrollmentResetCommand()
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", unclean, "--json"})
	err = command.Execute()
	if err == nil {
		t.Fatal("reset accepted a token file path with a repeated slash")
	}
	for name, message := range map[string]string{
		"text": commandFailureMessage(err, classifyCommandFailure(err)),
		"json": classifyCLIJSONError(err).Message,
	} {
		if !strings.Contains(message, "enrollment token file") || !strings.Contains(message, "repeated slashes") || !strings.Contains(message, "other accounts cannot change") || !strings.Contains(message, "512 bytes") || !strings.Contains(message, "Windows") {
			t.Errorf("%s message does not name the token file path: %q", name, message)
		}
	}
}
