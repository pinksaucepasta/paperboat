package hostruntimecmd

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// SYSTEM writes PaperboatSshd's files (Windows) only from a set the server signed for the machine and installation
// the host child is enrolled as, not older than the last one written; the login user can send anything.
func TestPaperboatdWritesOnlyVerifiedCASets(t *testing.T) {
	t.Setenv(usermode.Env, "1") // statedir trusts files owned by the test user only in user mode (Unix)
	public, _, _ := ed25519.GenerateKey(nil)
	sshKey, _ := ssh.NewPublicKey(public)
	ca := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshKey)))
	revoked := []string{"paperboat:user_a:session_a:m1"}
	_, attacker, _ := ed25519.GenerateKey(nil)
	good := authtest.CASet("m1", 2, 5, []string{ca}, revoked)
	parts := strings.Split(authtest.SignCASet(good), ".")
	stripped := good
	stripped.RevokedKeyIDs = nil
	strippedPayload, _ := json.Marshal(stripped)
	expired := good
	expired.Version, expired.IssuedAt, expired.ExpiresAt = 6, time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()

	platform := &sshPlatform{fakePlatform: &fakePlatform{root: true}}
	d := testPaperboatd(t, platform.fakePlatform)
	d.platform = platform
	d.sshKeys.keys = authtest.NewKeys()
	d.sshKeys.identity = func(context.Context) (localapi.LocalIdentity, error) {
		return localapi.LocalIdentity{MachineID: "m1", Generation: 2, SignedIn: true}, nil
	}
	steps := []struct {
		name   string
		token  string
		writes bool
	}{
		{"the server's current set", authtest.SignCASet(good), true},
		{"a CA signed by another key", authtest.Sign(attacker, authtest.KeyID, wire.CASetType, authtest.CASet("m1", 2, 6, []string{ca}, nil)), false},
		{"the revocation list stripped", parts[0] + "." + base64.RawURLEncoding.EncodeToString(strippedPayload) + "." + parts[2], false},
		{"a replayed older version", authtest.SignCASet(authtest.CASet("m1", 2, 4, []string{ca}, nil)), false},
		{"an expired set", authtest.SignCASet(expired), false},
		{"another machine's set", authtest.SignCASet(authtest.CASet("m2", 2, 6, []string{ca}, nil)), false},
		{"another installation's set", authtest.SignCASet(authtest.CASet("m1", 1, 6, []string{ca}, nil)), false},
		{"unsigned JSON", `{"keys":["` + ca + `"],"principal":"pb:m1"}`, false},
		{"the same set again", authtest.SignCASet(good), true},
	}
	for _, step := range steps {
		writes := platform.writes
		err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: step.token})
		if wrote := platform.writes > writes; wrote != step.writes || (err == nil) != step.writes {
			t.Fatalf("%s: wrote=%t err=%v", step.name, wrote, err)
		}
		if step.writes && (len(platform.keys) != 1 || platform.keys[0] != ca || len(platform.revoked) != 1) {
			t.Fatalf("%s: wrote keys %v revoked %v", step.name, platform.keys, platform.revoked)
		}
	}
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	record, parseErr := auth.ParseCASetRecord(data)
	if err != nil || parseErr != nil || record.LastVersion("m1") != 5 {
		t.Fatalf("applied record %+v: %v %v", record, err, parseErr)
	}
}
