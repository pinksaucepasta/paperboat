//go:build windows

package sessionowner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// DeepSeek B4b: the sessions process runs as the login user, not SYSTEM, so the catalog and descriptor it publishes
// are that user's own. The host child (the same user) must read them back; a catalog other accounts may write is
// refused.
func TestSessionsPublishedAsTheLoginUserReadBack(t *testing.T) {
	withSessionsState(t)
	token, err := windowssecurity.OpenEffectiveToken()
	if err != nil {
		t.Fatal(err)
	}
	user, err := token.GetTokenUser()
	_ = token.Close()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	if sid == "S-1-5-18" {
		t.Skip("run as a login user, as paperboatd runs the sessions process")
	}
	// paperboatd's __userdir ensure gives the login user its runtime directory.
	runtimeRoot := statedir.RuntimeDir()
	if err := os.MkdirAll(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := applyCatalogSecurity(runtimeRoot, "O:"+sid+windowssecurity.OwnerFullControlDirectoryDACL(sid)); err != nil {
		t.Fatal(err)
	}
	executable, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	generation, err := VersionGeneration(source.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	d := Descriptor{
		Schema: Schema, Generation: generation, Instance: SessionsInstance, Source: source,
		Executable: filepath.Clean(executable), RuntimeRoot: runtimeRoot, Endpoint: SessionsEndpoint(generation),
		OwnerSID: sid, Workspace: home, Shell: filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"),
	}
	if err := PublishSessions(d); err != nil {
		t.Fatalf("publish as the login user: %v", err)
	}
	got, err := Read(SessionsDescriptorPath(generation))
	if err != nil || got != d {
		t.Fatalf("read back: %+v, %v", got, err)
	}
	catalog := Catalog{Root: SessionsCatalogRoot(), OwnerSID: sid, Maximum: 2}
	all, err := catalog.ReadAll(t.Context(), SessionsInstance)
	if err != nil || len(all) != 1 || all[0] != d {
		t.Fatalf("catalog: %+v, %v", all, err)
	}
	// Publishing again over its own catalog and descriptor works (a restart of the same version).
	if err := PublishSessions(d); err != nil {
		t.Fatalf("publish again: %v", err)
	}
	// The next version deletes a terminal from this one's store once its process has ended.
	durable, err := store.Open(t.Context(), store.Config{Root: d.StoreRoot()})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(durable.CreateSession(t.Context(), store.Session{ID: "old", Name: "old", CWD: home, Columns: 80, Rows: 24, State: "closed", Generation: 1}), durable.Close()); err != nil {
		t.Fatal(err)
	}
	setAside := filepath.Join(d.StoreRoot(), "state.db.reset-20261225T000000Z")
	if err := os.WriteFile(setAside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	next := d
	next.Generation, next.Endpoint = strings.Repeat("a", 32), SessionsEndpoint(strings.Repeat("a", 32))
	for _, want := range []bool{true, false} {
		if deletion, err := DeleteArchived(t.Context(), next, "old"); err != nil || deletion.Deleted != want || len(deletion.Running) != 0 {
			t.Fatalf("delete from an ended version's store: %+v, %v; want deleted %t", deletion, err, want)
		}
	}
	if _, err := os.Lstat(setAside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the set-aside history is still there: %v", err)
	}
	// A catalog everyone may write is no longer the login user's alone.
	if err := applyCatalogSecurity(SessionsCatalogRoot(), "O:"+sid+"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;"+sid+")(A;OICI;FA;;;WD)"); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.ReadAll(t.Context(), SessionsInstance); !errors.Is(err, ErrInvalid) {
		t.Fatalf("catalog writable by everyone: %v", err)
	}
	// So is a descriptor another account owns.
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyCatalogSecurity(SessionsDescriptorPath(generation), "O:"+admins.String()+ownerDescriptorDACL(sid)); err == nil {
		if _, err := Read(SessionsDescriptorPath(generation)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("descriptor owned by Administrators: %v", err)
		}
	}
}
