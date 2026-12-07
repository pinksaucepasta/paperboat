package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run as root, install.sh uses a token file only when root or the sudo-invoking user owns it and nobody else
// can change it or swap it in its folder; any other file is ignored with one line and the install signs in.
func TestShellInstallerRootTrustsOnlyOwnTokenFiles(t *testing.T) {
	skipOnWindows(t)
	raw, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	start := strings.Index(body, `writable_by_others() {`)
	end := strings.Index(body, "if [ \"$pair\" = true ]; then\n  staged_token_file=")
	if start < 0 || end < start {
		t.Fatal("root token-file ownership block not found in install.sh")
	}
	// macOS names its stat by path; the shell mock below replaces it.
	block := strings.ReplaceAll(body[start:end], "/usr/bin/stat", "stat")
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		uid, owner, mode, dirMode, sudoUID string
		missing                            bool
		trusted                            bool
	}{
		"root-owned":                  {"0", "0", "600", "755", "", false, true},
		"sudo user owned":             {"0", "1000", "644", "700", "1000", false, true},
		"sudo user owned, sticky tmp": {"0", "1000", "600", "1777", "1000", false, true},
		"other user owned":            {"0", "1001", "600", "755", "1000", false, false},
		"other user, no sudo":         {"0", "1000", "600", "755", "", false, false},
		"root-owned g+w":              {"0", "0", "620", "755", "", false, false},
		"sudo user owned o+w":         {"0", "1000", "602", "755", "1000", false, false},
		"sudo user owned 0664":        {"0", "1000", "0664", "755", "1000", false, false},
		"folder others can write":     {"0", "0", "600", "777", "", false, false},
		"mode unreadable":             {"0", "0", "", "755", "", false, false},
		"missing file":                {"0", "0", "600", "755", "", true, false},
		"not root: not checked":       {"1000", "1001", "666", "777", "", false, true},
	} {
		for osName, statFlag := range map[string]string{"linux": "-c", "darwin": "-f"} {
			t.Run(osName+"/"+name, func(t *testing.T) {
				script := `set -eu
say() { printf '%s\n' "$*"; }
id() { echo "$UID_"; }
stat() { [ "$1" != -L ] || shift; [ "$1" = "$STATFLAG" ] || return 1; [ -e "$3" ] || return 1
  if [ "$3" = "$TOKEN" ]; then case "$2" in %u) echo "$OWNER";; %a|%Mp%Lp) [ -n "$MODE" ] || return 1; echo "$MODE";; esac; else echo "$DIRMODE"; fi; }
os="$OS_"; pair=true; join=false; setup=false; no_setup=false; token=; token_file="$TOKEN"
` + block + `
echo "pair=$pair join=$join file=$token_file"`
				command := exec.Command("sh", "-c", script)
				path := token
				if tc.missing {
					path = token + ".missing"
				}
				command.Env = append(os.Environ(), "UID_="+tc.uid, "OWNER="+tc.owner, "MODE="+tc.mode, "DIRMODE="+tc.dirMode, "SUDO_UID="+tc.sudoUID, "TOKEN="+path, "OS_="+osName, "STATFLAG="+statFlag)
				out, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				got := string(out)
				if tc.trusted != strings.Contains(got, "pair=true join=false file="+path) {
					t.Fatalf("trusted=%v, got %q", tc.trusted, got)
				}
				if !tc.trusted && (!strings.Contains(got, "pair=false join=true file=\n") || !strings.Contains(got, "signing in instead")) {
					t.Fatalf("an ignored token file must fall back to sign-in with one line, got %q", got)
				}
			})
		}
	}
}
