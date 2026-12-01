package hostruntimecmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// G-33: on a fresh Windows machine about half of "Starting the machine services..." was installing OpenSSH. The
// step now shows that part under its own label, switching when the OpenSSH folder and then pairing's install record appear.
func TestWindowsServicePhasesLabelTheOpenSSHInstall(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "OpenSSH")
	record := filepath.Join(dir, "openssh-install.json")
	phases := windowsServicePhases(filepath.Join(root, "sshd.exe"), root, record)
	if len(phases) != 3 || phases[1].text != "Installing OpenSSH (needed for pb ssh)..." {
		t.Fatalf("phases %+v", phases)
	}
	var out lockedBuffer
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- runPhasedStep(&out, phases, 10*time.Millisecond, func() error { <-release; return nil })
	}()
	waitFor := func(text string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(out.String(), text) {
			if time.Now().After(deadline) {
				t.Fatalf("no %q in %q", text, out.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("Starting the machine services...")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor("Installing OpenSSH (needed for pb ssh)...")
	if err := os.WriteFile(record, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("Finishing the machine services...")
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Count(got, "  ok (") != 3 || strings.ContainsAny(got, "\r\x1b") {
		t.Fatalf("plain output %q", got)
	}

	// OpenSSH already installed: one step, as before; a failure ends it failed.
	if err := os.WriteFile(filepath.Join(root, "sshd.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	single := windowsServicePhases(filepath.Join(root, "sshd.exe"), root, record)
	if len(single) != 1 || single[0].text != "Starting the machine services..." {
		t.Fatalf("installed phases %+v", single)
	}
	var plain lockedBuffer
	want := errors.New("boom")
	if err := runPhasedStep(&plain, single, 10*time.Millisecond, func() error { return want }); !errors.Is(err, want) || !strings.Contains(plain.String(), "  failed (") {
		t.Fatalf("err %v, output %q", err, plain.String())
	}
}
