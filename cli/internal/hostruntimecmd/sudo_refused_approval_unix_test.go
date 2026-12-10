//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

// A refused sudo, or one that still needs a password after `sudo -v`, must not be
// treated as approved: authorizeSudoForStep has to report false so the caller
// stops instead of running the privileged step as if it were authorized.
func TestApproveAdministratorStillRequiresApprovalWhenSudoNeedsAPassword(t *testing.T) {
	for _, test := range []struct {
		name   string
		script string
	}{
		{name: "refused", script: "#!/bin/sh\nexit 1\n"},
		// `sudo -v` succeeds but `sudo -n true` still fails: a password is still needed.
		{name: "password needed", script: "#!/bin/sh\nfor a; do [ \"$a\" = -v ] && exit 0; done\nexit 1\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := filepath.Join(t.TempDir(), "sudo")
			if err := os.WriteFile(fake, []byte(test.script), 0o700); err != nil {
				t.Fatal(err)
			}
			previous, previousRoot := sudoExecutable, runningAsRoot
			sudoExecutable, runningAsRoot = fake, func() bool { return false }
			t.Cleanup(func() { sudoExecutable, runningAsRoot = previous, previousRoot })
			if authorizeSudoForStep(t.Context()) {
				t.Fatal("refused or password-needed sudo must still require approval")
			}
		})
	}
}
