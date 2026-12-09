package adminclient

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	want, _ := filepath.Abs("/usr/local/bin/pb")
	if strings.Join(reran, " ") != want+" uninstall --yes" {
		t.Fatalf("rerun argv: %q", reran)
	}
}

func TestNonInteractiveAdminRefusalPrintsTheExactCommand(t *testing.T) {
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
	want := "Paperboat on this computer is used by alice. An administrator can change that with sudo pb set --user."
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
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "not running") || !errors.Is(err, adminapi.ErrUnavailable) {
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
}
