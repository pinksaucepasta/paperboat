package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxInstallerRunsTheVerifiedProductAndRejectsAWrongDigest(t *testing.T) {
	skipOnWindows(t)
	payload := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$PB_TEST_LOG\"\nif [ \"$1\" = install ] && [ \"$2\" = --json ]; then mkdir -p \"$PB_TEST_BIN\"; cp \"$0\" \"$PB_TEST_BIN/pb\"; chmod 0755 \"$PB_TEST_BIN/pb\"; printf '{\"ok\":true,\"data\":{\"executable\":\"%s\"}}\\n' \"$PB_TEST_BIN/pb\"; fi\n"
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "valid", false: "wrong digest"}[valid], func(t *testing.T) {
			r := newFakeRelease(t, "Linux", "x86_64", "pb-linux-amd64", payload)
			if !valid {
				write(t, r.file("pb-linux-amd64"), payload+"# tampered\n", 0o755)
			}
			log, bin := filepath.Join(r.root, "calls"), filepath.Join(r.root, "prefix", "bin")
			output, err := r.run(t, []string{"--no-setup"}, "PB_TEST_LOG="+log, "PB_TEST_BIN="+bin)
			calls, _ := os.ReadFile(log)
			if !valid {
				if err == nil || len(calls) != 0 || !strings.Contains(output, "does not match its signed checksum") {
					t.Fatalf("unverified payload executed: %v %s %s", err, calls, output)
				}
				return
			}
			if err != nil {
				t.Fatalf("installer: %v %s", err, output)
			}
			if want := "install --json\n--version\n"; string(calls) != want {
				t.Fatalf("calls %q; want %q", calls, want)
			}
			if got := r.downloads(t); got[len(got)-1] != "https://github.com/"+fakeRepo+"/releases/download/"+fakeVersion+"/pb-linux-amd64" {
				t.Fatalf("downloads = %q", got)
			}
		})
	}
}

func TestPairWithoutTokenFailsBeforeAnyDownload(t *testing.T) {
	skipOnWindows(t)
	r := newFakeRelease(t, "Linux", "x86_64", "pb-linux-amd64", "#!/bin/sh\n")
	output, err := r.run(t, []string{"--pair"})
	if err == nil || !strings.Contains(output, "--pair requires") {
		t.Fatalf("error = %v, output = %s", err, output)
	}
	if len(r.downloads(t)) != 0 {
		t.Fatalf("download ran before missing-token rejection: %q", r.downloads(t))
	}
}
