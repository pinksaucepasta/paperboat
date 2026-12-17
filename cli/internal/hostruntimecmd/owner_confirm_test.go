package hostruntimecmd

import (
	"bytes"
	"strings"
	"testing"
)

// --yes counts only when the elevated pb's parent is elevated (an elevated terminal, an administrator's SSH session):
// started through UAC by a standard process, it falls back to the console question, or is refused without a console.
func TestOwnerConfirmationHonoursYesOnlyFromAnElevatedParent(t *testing.T) {
	confirm := func(c OwnerConfirmation) (string, error) {
		var out bytes.Buffer
		c.Command, c.Server, c.Out = "pb pair", "https://control.example.test", &out
		err := c.Confirm("user_1", "ana@example.test")
		return out.String(), err
	}
	if _, err := confirm(OwnerConfirmation{Yes: true, Account: "user_1", YesAllowed: true}); err != nil {
		t.Fatalf("elevated parent, --yes --account user_1: %v", err)
	}
	if _, err := confirm(OwnerConfirmation{Yes: true, Account: "user_2", YesAllowed: true}); err == nil {
		t.Fatal("elevated parent, --yes for another account was accepted")
	}
	// The refusal must not tell someone who passed --yes --account to pass them (golden 2026-12-17 review).
	if _, err := confirm(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || !strings.Contains(err.Error(), "counts only from an elevated terminal") {
		t.Fatalf("standard parent, --yes without a console: %v", err)
	}
	if _, err := confirm(OwnerConfirmation{}); err == nil || !strings.Contains(err.Error(), "pass --yes --account user_1") {
		t.Fatalf("no console and no --yes must name exactly what to pass: %v", err)
	}
	out, err := confirm(OwnerConfirmation{Yes: true, Account: "user_1", Terminal: true, In: strings.NewReader("n\n")})
	if err == nil || !strings.Contains(out, "--yes is ignored") ||
		!strings.Contains(out, "Managed SSH will trust ana@example.test (account user_1 on control.example.test) on this machine. Continue? [y/N]") {
		t.Fatalf("standard parent, --yes and a declining console: %v %q", err, out)
	}
	if _, err := confirm(OwnerConfirmation{Yes: true, Account: "user_1", Terminal: true, In: strings.NewReader("y\n")}); err != nil {
		t.Fatalf("standard parent, the console said y: %v", err)
	}
}
