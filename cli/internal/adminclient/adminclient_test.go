package adminclient

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

func TestDecide(t *testing.T) {
	admin := &adminapi.RoleError{Need: adminapi.RoleAdmin}
	user := &adminapi.RoleError{Need: adminapi.RoleUser, LoginUser: "alice"}
	if Decide(admin, true) != ActionRerun || Decide(admin, false) != ActionPrintCommand {
		t.Fatal("admin refusal: want rerun when interactive, print otherwise")
	}
	if Decide(user, true) != ActionOtherAccount || Decide(user, false) != ActionOtherAccount {
		t.Fatal("user refusal: want the other-account message")
	}
}

func escalatorFor(err error, interactive bool, reran *[]string) Escalator {
	return Escalator{
		Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{}, err
		},
		Interactive: func() bool { return interactive },
		Executable:  func() (string, error) { return "/usr/local/bin/pb", nil },
		Args:        []string{"uninstall", "--yes"},
		Rerun: func(_ context.Context, executable string, args []string) (int, error) {
			*reran = append([]string{executable}, args...)
			return 3, nil
		},
	}
}

func TestInteractiveAdminRefusalRerunsTheSameCommand(t *testing.T) {
	var reran []string
	_, err := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleAdmin}, true, &reran).Do(context.Background(), adminapi.Request{Op: adminapi.OpUninstall})
	var exit RerunExit
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("want RerunExit 3, got %v", err)
	}
	// filepath.Abs puts a drive letter on Windows.
	if len(reran) != 3 || !strings.HasSuffix(filepath.ToSlash(reran[0]), "/usr/local/bin/pb") || strings.Join(reran[1:], " ") != "uninstall --yes" {
		t.Fatalf("rerun argv: %q", reran)
	}
}

// A live progress line is stopped before the elevated re-run, so sudo's password prompt stays readable.
func TestBeforeRerunRunsAheadOfTheElevatedRerun(t *testing.T) {
	var reran []string
	stopped := false
	escalator := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleAdmin}, true, &reran)
	ctx := BeforeRerun(context.Background(), func() { stopped = len(reran) == 0 })
	if _, err := escalator.Do(ctx, adminapi.Request{Op: adminapi.OpUpdateFrom}); !errors.As(err, new(RerunExit)) || !stopped {
		t.Fatalf("stopped=%v err=%v", stopped, err)
	}
}

// withSudo makes lookPath find (or miss) sudo, so no test depends on the host having it.
func withSudo(t *testing.T, installed bool) {
	original := lookPath
	t.Cleanup(func() { lookPath = original })
	lookPath = func(name string) (string, error) {
		if installed {
			return "/usr/bin/" + name, nil
		}
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
}

func TestNonInteractiveAdminRefusalPrintsTheExactCommand(t *testing.T) {
	withSudo(t, true)
	var reran []string
	_, err := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleAdmin}, false, &reran).Do(context.Background(), adminapi.Request{Op: adminapi.OpUninstall})
	var refusal *Refusal
	if !errors.As(err, &refusal) || len(reran) != 0 {
		t.Fatalf("want a refusal without a rerun, got %v (reran %v)", err, reran)
	}
	if want := "sudo -- /usr/local/bin/pb uninstall --yes"; !strings.Contains(refusal.Message, want) && !strings.Contains(refusal.Message, "Run as administrator") {
		t.Fatalf("message %q does not name %q", refusal.Message, want)
	}
}

func TestOtherAccountGetsTheOneSentence(t *testing.T) {
	var reran []string
	_, err := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleUser, LoginUser: "alice"}, true, &reran).Do(context.Background(), adminapi.Request{Op: adminapi.OpReset})
	want := "Paperboat on this computer is used by alice. An administrator can change that with pb set --user."
	if runtime.GOOS == "windows" { // no sudo there: the sentence names the elevated terminal
		want = "Paperboat on this computer is used by alice. An administrator can change that with pb set --user from an elevated terminal."
	}
	if err == nil || err.Error() != want || len(reran) != 0 {
		t.Fatalf("got %v (reran %v)", err, reran)
	}
}

func TestUnavailableAndServiceRefusalsAreSentences(t *testing.T) {
	var reran []string
	_, err := escalatorFor(errors.Join(adminapi.ErrUnavailable, errors.New("dial")), true, &reran).Do(context.Background(), adminapi.Request{Op: adminapi.OpOnline})
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "not running") || !strings.Contains(refusal.Message, "`"+StartCommand+"`") ||
		!errors.Is(err, adminapi.ErrUnavailable) {
		t.Fatalf("unavailable: got %v", err)
	}
	_, err = escalatorFor(&adminapi.Error{Code: adminapi.CodeUnavailable, Message: adminapi.ErrNotRoot.Error()}, true, &reran).Do(context.Background(), adminapi.Request{Op: adminapi.OpRecipeBind})
	if !errors.As(err, &refusal) || !errors.Is(err, adminapi.ErrNotRoot) {
		t.Fatalf("not root: got %v", err)
	}
}

func TestCommandQuoting(t *testing.T) {
	got := Command("linux", "/opt/my pb/pb", []string{"set", "--user", "o'neil"})
	if got != `sudo -- '/opt/my pb/pb' set --user 'o'\''neil'` {
		t.Fatalf("unix: %s", got)
	}
	// CommandLineToArgvW: backslashes double only before a quote and before the closing quote.
	got = Command("windows", `C:\pb\pb.exe`, []string{`a\"b`, `C:\My Dir\`, ""})
	if want := `C:\pb\pb.exe "a\\\"b" "C:\My Dir\\" ""`; !strings.HasPrefix(got, want+" (") {
		t.Fatalf("windows: %s, want %s", got, want)
	}
}

func TestPrintedCommandHidesARecipeToken(t *testing.T) {
	got := Command("linux", "/usr/local/bin/pb", []string{"pair", "pbr_secret"})
	if strings.Contains(got, "pbr_secret") || !strings.Contains(got, "<your pbr_ token>") {
		t.Fatalf("command %q", got)
	}
}

// The person may sit at the sudo or UAC prompt past the admin call's deadline: the re-run must not inherit it.
func TestRerunOutlivesTheAdminCallDeadline(t *testing.T) {
	// An expired deadline, not a cancel: a cancel must end the re-run (TestRerunKeepsTheCallersCancelButNotItsDeadline),
	// and escalate delivers it from context.AfterFunc's goroutine, so a pre-cancelled ctx raced the Rerun's check.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	e := Escalator{
		Interactive: func() bool { return true },
		Executable:  func() (string, error) { return "/usr/local/bin/pb", nil },
		Args:        []string{"uninstall"},
		Rerun: func(ctx context.Context, _ string, _ []string) (int, error) {
			if ctx.Err() != nil {
				t.Error("the re-run got the admin call's expired deadline")
			}
			return 0, nil
		},
	}
	var exit RerunExit
	if err := e.escalate(ctx, &adminapi.RoleError{Need: adminapi.RoleAdmin}); !errors.As(err, &exit) {
		t.Fatalf("want RerunExit, got %v", err)
	}
}

func TestAssumeYesAddsYesToTheRerun(t *testing.T) {
	t.Cleanup(func() { assumeYes = false })
	AssumeYes()
	if args := Default().Args; !slices.Contains(args, "--yes") {
		t.Fatalf("args %q", args)
	}
}

// The re-run carries this process's folders; the command a person is told to type does not.
func TestRerunArgsReachOnlyTheRerun(t *testing.T) {
	t.Cleanup(func() { rerunArgs = nil })
	AddRerunArgs("--account-env=")
	withSudo(t, true)
	for _, interactive := range []bool{true, false} {
		var reran []string
		e := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleAdmin}, interactive, &reran)
		e.rerunArgs = Default().rerunArgs
		_, err := e.Do(context.Background(), adminapi.Request{Op: adminapi.OpUninstall})
		if slices.Contains(reran, "--account-env=") != interactive || strings.Contains(fmt.Sprint(err), "account-env") {
			t.Fatalf("interactive %v: reran %q, err %v", interactive, reran, err)
		}
	}
}

// The elevated re-run drops the admin call's deadline (a person may take a while at the prompt) but a
// cancel (Ctrl-C, the terminal closing) still reaches it, so it never runs on unattended.
func TestRerunKeepsTheCallersCancelButNotItsDeadline(t *testing.T) {
	for name, cancelled := range map[string]bool{"cancelled": true, "deadline": false} {
		t.Run(name, func(t *testing.T) {
			escalator := escalatorFor(&adminapi.RoleError{Need: adminapi.RoleAdmin}, true, new([]string))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if cancelled {
				ctx, cancel = context.WithCancel(context.Background())
				go func() { time.Sleep(20 * time.Millisecond); cancel() }()
			}
			escalator.Rerun = func(rerunCtx context.Context, _ string, _ []string) (int, error) {
				select {
				case <-rerunCtx.Done():
					return -1, rerunCtx.Err()
				case <-time.After(300 * time.Millisecond):
					return 0, nil
				}
			}
			_, err := escalator.Do(ctx, adminapi.Request{Op: adminapi.OpUninstall})
			var exit RerunExit
			if gotCancelled := !errors.As(err, &exit); gotCancelled != cancelled {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
