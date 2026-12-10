//go:build !windows

package systemenv

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSystemEnvHelperProcess is the other Paperboat process of the tests below.
func TestSystemEnvHelperProcess(t *testing.T) {
	root := os.Getenv("PAPERBOAT_SYSTEMENV_HELPER_ROOT")
	if root == "" {
		t.Skip("subprocess fixture")
	}
	e := rootEnv(root)
	var err error
	switch mode := os.Getenv("PAPERBOAT_SYSTEMENV_HELPER"); mode {
	case "hold-install":
		_, err = e.Install(map[string]string{"FROM_A": "1"}, barrierManager{dir: filepath.Dir(root)})
	case "install":
		_, err = e.Install(map[string]string{"RACE": "install"}, nil)
	case "decline":
		_, err = e.Decline(nil)
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// barrierManager stops Install inside its critical section (after the record, at the service manager)
// until the test lets it go.
type barrierManager struct{ dir string }

func (m barrierManager) Set(context.Context, map[string]string) error {
	if err := os.WriteFile(filepath.Join(m.dir, "held"), nil, 0o600); err != nil {
		return err
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(m.dir, "go")); err == nil {
			return nil
		}
	}
	return errors.New("never told to go")
}
func (barrierManager) Unset(context.Context, []string) error { return nil }

func startHelper(t *testing.T, root, mode string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestSystemEnvHelperProcess$")
	command.Env = append(os.Environ(), "PAPERBOAT_SYSTEMENV_HELPER_ROOT="+root, "PAPERBOAT_SYSTEMENV_HELPER="+mode)
	output := &bytes.Buffer{}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	return command, output
}

// A process changing the ENV while another holds the lock waits for it, then starts from its result:
// it unsets the name the holder installed, and the final state is its own.
func TestAnotherProcessesChangeWaitsForTheHolderAndStartsFromItsResult(t *testing.T) {
	changes := map[string]func(Env, Manager) ([]string, error){
		"decline": func(e Env, m Manager) ([]string, error) { return e.Decline(m) },
		"install": func(e Env, m Manager) ([]string, error) { return e.Install(map[string]string{"FROM_B": "2"}, m) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "root")
			holder, output := startHelper(t, root, "hold-install")
			held := filepath.Join(dir, "held")
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(held); err == nil {
					break
				}
				if time.Now().After(deadline) {
					_ = holder.Process.Kill()
					t.Fatalf("holder never reached its critical section: %s", output)
				}
			}
			e, m := rootEnv(root), &fakeManager{}
			done := make(chan error, 1)
			go func() { _, err := change(e, m); done <- err }()
			select {
			case err := <-done:
				t.Fatalf("%s ran while another process held the lock: %v", name, err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := holder.Wait(); err != nil {
				t.Fatalf("holder: %v\n%s", err, output)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("%s never ran after the holder released the lock", name)
			}
			if got := strings.Join(m.unset, ","); got != "FROM_A" {
				t.Fatalf("%s did not start from the holder's result: unset %q", name, got)
			}
			record, err := e.ReadRecord()
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := record.Values["FROM_A"]; ok || (name == "install") != (record.Values["FROM_B"] == "2") {
				t.Fatalf("final record is not %s's: %+v", name, record)
			}
		})
	}
}

// Install and Decline racing from two processes always end in one of the two serial outcomes: the
// record and the files agree.
func TestInstallRacingDeclineEndsInASerialOutcome(t *testing.T) {
	for i := range 20 {
		root := filepath.Join(t.TempDir(), "root")
		e := rootEnv(root)
		if _, err := e.Install(map[string]string{"RACE": "before"}, nil); err != nil {
			t.Fatal(err)
		}
		install, installOutput := startHelper(t, root, "install")
		decline, declineOutput := startHelper(t, root, "decline")
		if err := install.Wait(); err != nil {
			t.Fatalf("install: %v\n%s", err, installOutput)
		}
		if err := decline.Wait(); err != nil {
			t.Fatalf("decline: %v\n%s", err, declineOutput)
		}
		record, err := e.ReadRecord()
		if err != nil {
			t.Fatal(err)
		}
		exports, exportsErr := os.ReadFile(e.ExportsPath())
		installedLast := record.Values["RACE"] == "install" && strings.Contains(string(exports), "RACE='install'")
		declinedLast := len(record.Values) == 0 && len(record.Files) == 0 && errors.Is(exportsErr, fs.ErrNotExist)
		if !installedLast && !declinedLast {
			t.Fatalf("round %d: record %+v and exports %q (%v) are no serial outcome", i, record, exports, exportsErr)
		}
	}
}
