package servercmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
)

func TestRunAdminRejectsUnknownOperation(t *testing.T) {
	err := runAdmin([]string{"usage-key", "revoke"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "mint-key withdraw") {
		t.Fatalf("error = %v", err)
	}
}

func TestAdminOperatorSetupTokenPrintsTheFirstOperatorsLink(t *testing.T) {
	t.Setenv("PAPERBOAT_OPERATOR_EMAIL", "")
	t.Setenv("PAPERBOAT_ENCRYPTION_KEY", "test-encryption-key-0123456789abcdef")
	if err := runAdmin([]string{"operator-setup-token"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_OPERATOR_EMAIL") {
		t.Fatalf("without an operator email = %v", err)
	}
	t.Setenv("PAPERBOAT_OPERATOR_EMAIL", "ops@example.test")
	t.Setenv("PAPERBOAT_ADMIN_ORIGIN", "https://admin.example.test")
	var out bytes.Buffer
	if err := runAdmin([]string{"operator-setup-token"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	service := &operatorauth.Service{BootstrapEmail: "ops@example.test", SecretKey: "test-encryption-key-0123456789abcdef"}
	token, _ := service.SetupToken()
	link, _, _ := strings.Cut(out.String(), "\n")
	at, err := url.Parse(link)
	if err != nil || at.Host != "admin.example.test" || at.Path != "/login" || at.RawQuery != "" {
		t.Fatalf("printed %q", out.String())
	}
	// The page reads both after the #, which no server gets.
	if held, err := url.ParseQuery(at.EscapedFragment()); err != nil || held.Get("invite") != token || held.Get("email") != "ops@example.test" {
		t.Fatalf("the link holds %v (%v)", held, err)
	}
}

// enroll-node belongs to the edition with several servers: the core says so, the other runs it and lists it.
func TestOnlyTheEditionWithSeveralServersEnrollsNodes(t *testing.T) {
	err := run([]string{"paperboat-server", "enroll-node", "-region", "mumbai"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "several server machines") {
		t.Fatalf("core: enroll-node = %v", err)
	}
	var help bytes.Buffer
	printUsage(&help)
	if strings.Contains(help.String(), "enroll-node") {
		t.Fatal("core lists enroll-node")
	}
	var got []string
	edition = app.Edition{Commands: []app.Command{{Name: "enroll-node", Usage: "enroll-node -host H", Run: func(args []string, _, _ io.Writer) error {
		got = args
		return nil
	}}}}
	t.Cleanup(func() { edition = app.Edition{} })
	if err := run([]string{"paperboat-server", "enroll-node", "-host", "h"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil || !slices.Equal(got, []string{"-host", "h"}) {
		t.Fatalf("edition: args %v, %v", got, err)
	}
	printUsage(&help)
	if !strings.Contains(help.String(), "paperboat-server enroll-node -host H") {
		t.Fatalf("help = %s", help.String())
	}
}

func TestVersionNamesTheSourceCommit(t *testing.T) {
	version, commit := buildinfo.Version, buildinfo.Commit
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit = version, commit })
	sha := strings.Repeat("a", 40)
	for built, want := range map[string]string{
		sha:       "paperboat-server 2026.01.02.3 (revision " + sha + ")\n",
		"unknown": "paperboat-server 2026.01.02.3\n",
	} {
		buildinfo.Version, buildinfo.Commit = "2026.01.02.3", built
		var out bytes.Buffer
		if err := run([]string{"paperboat-server", "--version"}, &out, &out); err != nil || out.String() != want {
			t.Fatalf("commit %q: %q, %v", built, out.String(), err)
		}
	}
}

func TestAdminLinkIsTheFirstOperatorsWithoutOwnAccountsOnPostgres(t *testing.T) {
	store := testDatabase(t)
	forget := func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.operator_bootstrap`); err != nil {
			t.Fatal(err)
		}
	}
	forget()
	before := edition
	t.Cleanup(func() { edition = before })
	edition = app.Edition{Parts: func(app.Core) (app.Parts, error) { return app.Parts{}, nil }}
	t.Setenv("PAPERBOAT_OPERATOR_EMAIL", "ops@example.test")
	t.Setenv("PAPERBOAT_ADMIN_ORIGIN", "https://admin.example.test")
	t.Setenv("PAPERBOAT_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	var link, token bytes.Buffer
	if err := errors.Join(runAdminLink(nil, &link, &bytes.Buffer{}), runAdminOperatorSetupToken(nil, &token, &bytes.Buffer{})); err != nil {
		t.Fatal(err)
	}
	if token.Len() == 0 || link.String() != token.String() {
		t.Errorf("%q", link.String())
	}
	if err := runAdminLink([]string{"-email", "a@example.test"}, &link, &link); err == nil {
		t.Error("an option that does nothing here was accepted")
	}

	// The first admin's setup used the token up.
	const admin = "operator_00000000-0000-4000-8000-0000000000aa"
	t.Cleanup(func() {
		forget()
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, admin)
	})
	for _, query := range []string{
		`INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,'admin-link@example.test','x')`,
		`INSERT INTO paperboat.operator_bootstrap(consumed_at,operator_id) VALUES(now(),$1)`,
	} {
		if _, err := store.Pool().Exec(t.Context(), query, admin); err != nil {
			t.Fatal(err)
		}
	}
	link.Reset()
	if err := runAdminLink(nil, &link, &bytes.Buffer{}); err != nil || strings.Contains(link.String(), strings.TrimSpace(token.String())) || !strings.Contains(link.String(), "There is an admin already") {
		t.Errorf("with an admin: %q %v", link.String(), err)
	}
}
