package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run as root, install.sh uses a token file only when root or the sudo-invoking user owns it and nobody else
// can change it; any other file is ignored with one line and the install falls back to signing in.
func TestShellInstallerRootTrustsOnlyOwnTokenFiles(t *testing.T) {
	raw, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	start := strings.Index(body, `if [ -n "$token_file" ] && [ "$(id -u)" = 0 ]; then`)
	end := strings.Index(body, "if [ \"$pair\" = true ]; then\n  staged_token_file=")
	if start < 0 || end < start {
		t.Fatal("root token-file ownership block not found in install.sh")
	}
	block := body[start:end]
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		uid, owner, mode, sudoUID string
		trusted                   bool
	}{
		"root-owned":            {"0", "0", "600", "", true},
		"sudo user owned":       {"0", "1000", "644", "1000", true},
		"other user owned":      {"0", "1001", "600", "1000", false},
		"other user, no sudo":   {"0", "1000", "600", "", false},
		"root-owned g+w":        {"0", "0", "620", "", false},
		"sudo user owned o+w":   {"0", "1000", "602", "1000", false},
		"sudo user owned 0664":  {"0", "1000", "0664", "1000", false},
		"not root: not checked": {"1000", "1001", "666", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			script := `id() { echo "$UID_"; }
stat() { [ "$1" = -f ] && return 1; case "$2" in %u) echo "$OWNER";; %a) echo "$MODE";; esac; }
pair=true; token=; token_file="$TOKEN"
` + block + `
echo "pair=$pair file=$token_file"`
			command := exec.Command("sh", "-c", script)
			command.Env = append(os.Environ(), "UID_="+tc.uid, "OWNER="+tc.owner, "MODE="+tc.mode, "SUDO_UID="+tc.sudoUID, "TOKEN="+token)
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got := string(out)
			if tc.trusted != strings.Contains(got, "pair=true file="+token) {
				t.Fatalf("trusted=%v, got %q", tc.trusted, got)
			}
			if !tc.trusted && (!strings.Contains(got, "pair=false file=\n") || !strings.Contains(got, "signing in instead")) {
				t.Fatalf("an ignored token file must fall back to sign-in with one line, got %q", got)
			}
		})
	}
}
