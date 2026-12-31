package hostruntimecmd

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// On a platform whose sshd reads the login user's own files (Unix, no SSHKeys) recipeOwner pins nothing and
// refuses nothing, whatever account id the recipe session named.
func TestCovR2SshdRecipeOwnerWithoutSSHKeysPlatform(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	for _, id := range []string{"", "bad account", `bad"account`, strings.Repeat("a", 129), "owner"} {
		if err := d.recipeOwner(t.Context(), id, "m1", "at"); err != nil {
			t.Errorf("recipeOwner(%q) = %v; want nil on a platform without SSHKeys", id, err)
		}
	}
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pin file err = %v; want it absent (no pin written)", err)
	}
}

// On the SSHKeys platform an invalid account id is refused before anything is pinned or written, and a valid id
// pins that account (clearing any previous CAs first, as pinOwner does).
func TestCovR2SshdRecipeOwnerPinsOnlyAValidAccountOnSSHKeysPlatform(t *testing.T) {
	d, platform := sshKeysTestPaperboatd(t)
	for _, id := range []string{"", "bad account", `bad"account`, strings.Repeat("a", 129)} {
		err := d.recipeOwner(t.Context(), id, "m1", "at")
		if err == nil || err.Error() != "the recipe session named no valid account" {
			t.Errorf("recipeOwner(%q) = %v; want refusal naming no valid account", id, err)
		}
	}
	if platform.writes != 0 {
		t.Fatalf("platform writes = %d; want 0 for refused account ids", platform.writes)
	}
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pin file err = %v; want it absent after refused account ids", err)
	}
	if err := d.recipeOwner(t.Context(), "owner", "m1", "at"); err != nil {
		t.Fatal(err)
	}
	if platform.writes != 1 || platform.keys != nil {
		t.Fatalf("platform writes = %d keys = %v; want 1 clearing write with no keys", platform.writes, platform.keys)
	}
	if pin := caSetPin(t); pin.OwnerAccountID != "owner" {
		t.Fatalf("pin = %+v; want owner account pinned", pin)
	}
	if log := d.stderr.(*bytes.Buffer).String(); !strings.Contains(log, `managed SSH now trusts account "owner"`) {
		t.Fatalf("stderr = %q; want the pinned-account line", log)
	}
}
