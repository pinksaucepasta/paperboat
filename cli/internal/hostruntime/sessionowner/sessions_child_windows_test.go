//go:build windows

package sessionowner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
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
	catalog := Catalog{Root: SessionsCatalogRoot(), ConfigRoot: filepath.Dir(SessionsCatalogRoot()), User: "enrolled", Group: "enrolled", OwnerSID: sid, Maximum: 2}
	all, err := catalog.ReadAll(t.Context(), SessionsInstance)
	if err != nil || len(all) != 1 || all[0] != d {
		t.Fatalf("catalog: %+v, %v", all, err)
	}
	// Publishing again over its own catalog and descriptor works (a restart of the same version).
	if err := PublishSessions(d); err != nil {
		t.Fatalf("publish again: %v", err)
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
