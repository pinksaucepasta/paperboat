package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// Every surface (install summary, pairing, pb trust, pb status, pb doctor) says what is not set up, why, and the retry.
func TestBrowserTrustPendingMessageNamesTheDomainTheReasonAndTheRetry(t *testing.T) {
	for _, c := range []struct{ goos, domain, why, want string }{
		{"darwin", "example.test", trustNotApproved, "Browser HTTPS for *.example.test isn't set up: the certificate prompt wasn't approved, or macOS refused the certificate. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"darwin", "example.test", trustNoScreen, "Browser HTTPS for *.example.test isn't set up: macOS asks for approval on the Mac's screen and nobody is signed in there. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"darwin", "example.test", trustOverSSH, "Browser HTTPS for *.example.test isn't set up: this is an SSH session, and macOS shows the certificate prompt only on the Mac's screen. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"windows", "example.test", trustNotTrusted, "Browser HTTPS for *.example.test isn't set up: the certificate isn't trusted yet. Everything else works. To enable it, run `pb trust`."},
		{"linux", "", trustNotTrusted, "Browser HTTPS isn't set up: the certificate isn't trusted yet. Everything else works. To enable it, run `pb trust`."},
	} {
		if got := browserTrustPendingMessage(c.goos, c.domain, c.why); got != c.want {
			t.Errorf("%s: got %q\nwant %q", c.goos, got, c.want)
		}
	}
}

// fakeMacTrust makes this computer a Mac with someone signed in at its screen, a local (not SSH) terminal for sudo,
// and trust pending; the returned slice records each elevated command instead of running it.
func fakeMacTrust(t *testing.T, sudoErr *error) *[]*exec.Cmd {
	t.Helper()
	restoreStatus, restoreMac, restoreScreen, restoreTerminal, restoreSudo := installedGuardStatus, trustPromptsAtScreen, macScreenUser, sudoTerminal, runSudo
	t.Cleanup(func() {
		installedGuardStatus, trustPromptsAtScreen, macScreenUser, sudoTerminal, runSudo = restoreStatus, restoreMac, restoreScreen, restoreTerminal, restoreSudo
	})
	for _, name := range []string{"SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY"} {
		t.Setenv(name, "")
	}
	installedGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
		return machineguard.RuntimeStatus{Ready: true, BrowserDomain: "example.test"}, nil
	}
	trustPromptsAtScreen = true
	macScreenUser = func(context.Context) bool { return true }
	sudoTerminal = func() bool { return true }
	var ran []*exec.Cmd
	runSudo = func(command *exec.Cmd) error {
		ran = append(ran, command)
		if *sudoErr == nil {
			fmt.Fprintln(command.Stdout, "Browser HTTPS is set up.")
		}
		return *sudoErr
	}
	return &ran
}

// The guard's start only checks certificate trust, so pairing at the Mac runs `sudo -- <pb> trust` (the prompt
// `pb trust` shows), with its output on stderr.
func TestLoginPairingAsksForTheMacCertificateApproval(t *testing.T) {
	stateRoot := enrollPairState(t)
	var sudoErr error
	ran := fakeMacTrust(t, &sudoErr)
	enrollPairExecute(t, func(context.Context, []string, io.Reader, io.Writer, io.Writer) int {
		enrollSaveRegistration(t, stateRoot, "machine_new")
		return 0
	})
	var calls []string
	ctx := enrollReplaceRecorder(t.Context(), &calls)
	var out, errOut bytes.Buffer
	c := enrollPairCommand(t, ctx, &out, &errOut)
	enrollment := &config.LoginEnrollment{BootstrapToken: "one-shot-token", WorkspaceID: "personal", ExpiresAt: time.Now().Add(10 * time.Minute)}
	if err := pairLoginEnrollment(c, "https://api.example.test", enrollment); err != nil {
		t.Fatalf("pair login enrollment: %v", err)
	}
	if len(*ran) != 1 {
		t.Fatalf("pairing ran %d elevated commands, want sudo pb trust once; stderr %q", len(*ran), errOut.String())
	}
	args := (*ran)[0].Args
	if len(args) != 4 || args[0] != "/usr/bin/sudo" || args[1] != "--" || !filepath.IsAbs(args[2]) || args[3] != "trust" {
		t.Fatalf("elevated command %q, want /usr/bin/sudo -- <absolute pb> trust", args)
	}
	if out.String() != "" || !strings.Contains(errOut.String(), "asking for permission") ||
		!strings.Contains(errOut.String(), "Browser HTTPS is set up.") || strings.Contains(errOut.String(), "isn't set up") {
		t.Fatalf("stdout %q stderr %q, want pb trust's outcome on stderr and no pending warning", out.String(), errOut.String())
	}
}

// When nobody can answer the prompt the install says why at once, and never claims a prompt was declined.
func TestInstallSaysWhyItCannotAskForBrowserTrust(t *testing.T) {
	var sudoErr error
	ran := fakeMacTrust(t, &sudoErr)
	warn := func(ask bool) string {
		t.Helper()
		got := installedTrustWarnings(context.Background(), io.Discard, ask)
		if len(got) != 1 || strings.Contains(got[0], "wasn't approved") {
			t.Fatalf("warnings %q, want one that never says a prompt was declined", got)
		}
		return got[0]
	}
	if got := warn(false); !strings.Contains(got, ": "+trustNotTrusted+".") {
		t.Errorf("pb status: %q", got)
	}
	t.Setenv("SSH_CLIENT", "192.0.2.1 50000 22")
	if got, want := warn(true), browserTrustPendingMessage(runtime.GOOS, "example.test", trustOverSSH); got != want {
		t.Errorf("over SSH: %q, want %q", got, want)
	}
	t.Setenv("SSH_CLIENT", "")
	macScreenUser = func(context.Context) bool { return false }
	if got := warn(true); !strings.Contains(got, ": "+trustNoScreen+".") {
		t.Errorf("nobody at the screen: %q", got)
	}
	macScreenUser = func(context.Context) bool { return true }
	sudoTerminal = func() bool { return false }
	if got := warn(true); !strings.Contains(got, ": "+trustNoTerminal+".") {
		t.Errorf("no terminal: %q", got)
	}
	if len(*ran) != 0 {
		t.Fatalf("asked %d times where nobody could answer", len(*ran))
	}
	sudoTerminal = func() bool { return true }
	sudoErr = exec.ErrNotFound
	if got := warn(true); !strings.Contains(got, ": "+trustNoSudo+".") || len(*ran) != 1 {
		t.Errorf("sudo missing: %q ran %d", got, len(*ran))
	}
	trustPromptsAtScreen = false // Linux and Windows trust without a prompt at the guard's start
	if got := warn(true); !strings.Contains(got, ": "+trustNotTrusted+".") || len(*ran) != 1 {
		t.Errorf("no prompt platform: %q ran %d", got, len(*ran))
	}
}

func TestTrustCommandIsIdempotentAndReportsPendingAsAWarning(t *testing.T) {
	restoreStatus, restoreAdmin, restoreMac, restoreScreen := installedGuardStatus, adminDo, trustPromptsAtScreen, macScreenUser
	t.Cleanup(func() {
		installedGuardStatus, adminDo, trustPromptsAtScreen, macScreenUser = restoreStatus, restoreAdmin, restoreMac, restoreScreen
	})
	trustPromptsAtScreen = false
	for _, name := range []string{"SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY"} {
		t.Setenv(name, "")
	}
	retries := 0
	var retryErr error
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpTrust || len(request.Args) != 0 {
			t.Errorf("pb trust sent %+v", request)
		}
		retries++
		return adminapi.Response{}, retryErr
	}
	run := func(trusted bool) (string, string, error) {
		installedGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
			return machineguard.RuntimeStatus{Ready: true, TrustReady: trusted, BrowserDomain: "example.test", RootCA: []byte("root certificate")}, nil
		}
		command := trustCommand()
		var out, errOut bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&errOut)
		command.SetArgs(nil)
		err := command.Execute()
		return out.String(), errOut.String(), err
	}
	stores, storeErr := 0, error(nil)
	restoreStores := installBrowserStores
	t.Cleanup(func() { installBrowserStores = restoreStores })
	installBrowserStores = func(_ context.Context, root []byte) error {
		if string(root) != "root certificate" {
			t.Errorf("browser stores got %q", root)
		}
		stores++
		return storeErr
	}
	if out, _, err := run(true); err != nil || out != "Browser HTTPS is already set up.\n" || retries != 0 || stores != 1 {
		t.Fatalf("already trusted: out %q err %v retries %d", out, err, retries)
	}
	restoreUnopened := unopenedBrowsers
	t.Cleanup(func() { unopenedBrowsers = restoreUnopened })
	unopenedBrowsers = func() []string { return []string{"Chromium"} }
	if _, errOut, err := run(true); err != nil || !strings.Contains(errOut, "Chromium does not trust") {
		t.Fatalf("a browser that was never opened: %q err %v", errOut, err)
	}
	unopenedBrowsers = func() []string { return nil }
	storeErr = errors.New("install certutil")
	if out, _, err := run(true); err == nil || out != "" || !strings.Contains(userFacingError(err), "install certutil") {
		t.Fatalf("a browser that does not trust it: out %q err %v", out, err)
	}
	storeErr = nil
	if out, _, err := run(false); err != nil || out != "Browser HTTPS is set up.\n" || retries != 1 {
		t.Fatalf("approved: out %q err %v retries %d", out, err, retries)
	}
	retryErr = &adminclient.Refusal{Message: "waiting", Cause: &adminapi.Error{Code: adminapi.CodeTrustPending}}
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNotTrusted) || !strings.Contains(errOut, "pb trust") {
		t.Fatalf("pending: stderr %q err %v", errOut, err)
	}
	// On a Mac the prompt was shown, so pending means it was not approved; with nobody at the screen pb trust says
	// so and asks nothing.
	trustPromptsAtScreen = true
	macScreenUser = func(context.Context) bool { return true }
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNotApproved) {
		t.Fatalf("Mac not approved: stderr %q err %v", errOut, err)
	}
	macScreenUser = func(context.Context) bool { return false }
	before := retries
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNoScreen) || retries != before {
		t.Fatalf("nobody at the screen: stderr %q err %v retries %d->%d", errOut, err, before, retries)
	}
	macScreenUser = func(context.Context) bool { return true }
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22")
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustOverSSH) || retries != before {
		t.Fatalf("over SSH: stderr %q err %v retries %d->%d", errOut, err, before, retries)
	}
}
