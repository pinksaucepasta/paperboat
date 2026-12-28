//go:build windows

package process

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"golang.org/x/sys/windows"
)

// TestHelperCatchesCtrlC is the program of TestPowerShellTerminal that handles Ctrl-C itself and stays running.
func TestHelperCatchesCtrlC(t *testing.T) {
	if os.Getenv("PB_TEST_CATCH_CTRL_C") != "1" {
		return
	}
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, os.Interrupt)
	fmt.Println("catcher-" + "ready")
	select {
	case <-caught:
		fmt.Println("catcher-" + "caught")
	case <-time.After(60 * time.Second):
		os.Exit(1)
	}
	time.Sleep(3 * time.Second)
	fmt.Println("catcher-" + "survived")
	os.Exit(0)
}

var terminalSequences = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]`)

type heldTerminal struct {
	t        *testing.T
	manager  *session.Manager
	id       string
	key      session.InputKey
	output   []byte
	consumed int // of the visible text: each wait looks only past the last one
}

func (h *heldTerminal) visible() string {
	for {
		event, ok, err := h.manager.Next(h.id, h.key.AttachmentID)
		if err != nil || !ok {
			return terminalSequences.ReplaceAllString(string(h.output), "")
		}
		h.output = append(h.output, event.Data...)
	}
}

// The deadline is only a hang guard: a cold PowerShell on a hosted runner can take half a minute to start.
func (h *heldTerminal) wait(what string, ready func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(120 * time.Second); !ready(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			text := h.visible()
			snapshot, _ := h.manager.Snapshot(h.id)
			h.t.Fatalf("%s: title=%q state=%v exit=%+v output tail=%q", what, snapshot.Title, snapshot.State, snapshot.Exit, text[max(0, len(text)-1500):])
		}
	}
}

func (h *heldTerminal) expect(text string) {
	h.t.Helper()
	h.wait("waiting for "+text, func() bool {
		found := strings.Index(h.visible()[h.consumed:], text)
		if found >= 0 {
			h.consumed += found + len(text)
		}
		return found >= 0
	})
}

func (h *heldTerminal) send(data string) {
	h.t.Helper()
	h.key.InputSequence++
	if _, err := h.manager.Write(h.id, h.key, []byte(data)); err != nil {
		h.t.Fatal(err)
	}
}

// ctrlC is what the host does with a lone Ctrl-C frame: offer it as an interrupt, then write it.
func (h *heldTerminal) ctrlC() {
	h.t.Helper()
	h.key.InputSequence++
	h.manager.Interrupt(h.id, h.key, 0x03)
	if _, err := h.manager.Write(h.id, h.key, []byte{0x03}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *heldTerminal) title(want string) {
	h.t.Helper()
	h.wait("waiting for the title "+want, func() bool {
		h.visible()
		snapshot, err := h.manager.Snapshot(h.id)
		return err == nil && snapshot.Title == want
	})
}

// prompt waits for the shell's next prompt. After a Ctrl-C the console drops what was typed ahead, so nothing is typed
// before it.
func (h *heldTerminal) prompt() {
	h.t.Helper()
	h.expect("start folder>")
}

// testProfiles writes a marker into both editions' profile.ps1 (the files pb env hook writes) under the test's own
// USERPROFILE, which the shell is then given: Windows finds Documents through that variable.
func testProfiles(t *testing.T, home string) {
	t.Helper()
	for _, edition := range []string{"WindowsPowerShell", "PowerShell"} {
		profile := filepath.Join(home, "Documents", edition, "profile.ps1")
		if err := os.MkdirAll(filepath.Dir(profile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(profile, []byte("$global:PaperboatTestProfile = 'loaded'\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A new terminal is PowerShell: everything a person does in one, through the launcher and session manager the host uses.
func TestPowerShellTerminal(t *testing.T) {
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	for name, shell := range map[string]string{
		"pwsh":       filepath.Join(programFiles, "PowerShell", "7", "pwsh.exe"),
		"powershell": filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := os.Stat(shell); err != nil {
				t.Skipf("%s is not installed", shell)
			}
			powerShellTerminal(t, shell)
		})
	}
}

func powerShellTerminal(t *testing.T, shell string) {
	root := t.TempDir()
	start := filepath.Join(root, "start folder")
	if err := os.Mkdir(start, 0o700); err != nil {
		t.Fatal(err)
	}
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(session.ManagerConfig{LaunchContext: func(ctx context.Context, c pty.Command) (session.PTYProcess, error) {
		var err error
		if c.Env, err = envinject.Merge(c.Env, session.LaunchEnvironment(ctx)); err != nil { // as the session owner does
			return nil, err
		}
		return adapter.Start(c)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown(context.Background())
	environment, err := BaseEnvironment(shell)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	testProfiles(t, home)
	environment = replaceEnvironment(environment, "USERPROFILE", home)
	launcher, err := NewShellLauncher(shell, environment, manager)
	if err != nil {
		t.Fatal(err)
	}
	ctx := session.WithLaunchEnvironment(context.Background(), []string{"PB_ENV_VALUE=λ-值"})
	created, err := launchWithServiceHandles(func() (session.Snapshot, error) {
		return launcher.Launch(ctx, LaunchRequest{ID: "powershell_terminal", Name: "powershell", CWD: start, Dimensions: pty.Dimensions{Columns: 200, Rows: 30}})
	})
	if err != nil {
		t.Fatal(err)
	}
	// As a client's window attaches: only such an attachment's size reaches the terminal.
	owner := session.Participant{AttachmentID: "attachment", ClientID: "client", Role: "owner", ConnectedAt: time.Now()}
	if _, err = manager.AttachParticipant(created.ID, owner, 0); err != nil {
		t.Fatal(err)
	}
	h := &heldTerminal{t: t, manager: manager, id: created.ID, key: session.InputKey{ClientID: "client", AttachmentID: "attachment", Generation: created.Generation}}

	h.expect("PS ")
	if text := h.visible(); strings.Contains(text, "Copyright") || strings.Contains(text, "PowerShell 7.") {
		t.Fatalf("the shell printed its logo: %q", text)
	}
	h.send("'start=' + (Split-Path -Leaf (Get-Location).Path)\r")
	h.expect("start=start folder")
	h.send("'env=' + $env:PB_ENV_VALUE + ' typed=' + '紙船'\r")
	h.expect("env=λ-值 typed=紙船")
	h.send("'profile=' + $global:PaperboatTestProfile + ' from ' + $PROFILE.CurrentUserAllHosts\r")
	h.expect("profile=loaded")

	if err := manager.Resize(created.ID, "attachment", pty.Dimensions{Columns: 150, Rows: 37}); err != nil {
		t.Fatal(err)
	}
	h.send("'size=' + $Host.UI.RawUI.WindowSize.Width + 'x' + $Host.UI.RawUI.WindowSize.Height\r")
	h.expect("size=150x37")

	// A running command names the terminal, its arguments do not; the prompt clears the name.
	h.send("ping -n 5 127.0.0.1\r")
	h.title("ping")
	h.title("")
	h.expect("Ping statistics")
	h.prompt()

	// Ctrl-C: a native program, a command of the shell itself, and a program that handles the key and stays.
	h.send("ping -t 127.0.0.1\r")
	h.expect("Reply from")
	h.ctrlC()
	h.expect("Control-C")
	h.prompt()
	h.send("'pings=' + @(Get-CimInstance Win32_Process -Filter ('ParentProcessId=' + $PID + \" and Name='PING.EXE'\")).Count\r")
	h.expect("pings=0")
	h.send("'sleep' + 'ing'; Start-Sleep 300\r")
	h.expect("sleeping")
	h.ctrlC()
	h.prompt()
	h.send("'after-' + 'sleep'\r")
	h.expect("after-sleep")
	h.send("$env:PB_TEST_CATCH_CTRL_C='1'; & '" + os.Args[0] + "' '-test.run=^TestHelperCatchesCtrlC$'\r")
	h.expect("catcher-ready")
	h.ctrlC()
	h.expect("catcher-caught")
	h.expect("catcher-survived")
	h.prompt()
	h.send("'after-' + 'catcher'\r")
	h.expect("after-catcher")

	h.send("exit 7\r")
	h.wait("waiting for exit", func() bool {
		h.visible()
		snapshot, err := manager.Snapshot(created.ID)
		return err == nil && snapshot.Exit != nil && snapshot.Exit.Code == 7
	})
}
