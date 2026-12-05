//go:build darwin || linux

package hostinstall

import (
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// A fresh machine guard learns the local access domain from the server the install
// request names, so an unenrolled supplied install must not drop it.
func TestUnboundSuppliedRequestKeepsTheControlURL(t *testing.T) {
	request := unboundSuppliedRequest(Request{Schema: SchemaV1, Platform: "linux", User: "tester", UID: 1000, GID: 1000, Group: "tester", Home: "/home/tester", Executable: "/home/tester/pb", ControlURL: "https://api.example.test", Force: true})
	if request.ControlURL != "https://api.example.test" {
		t.Fatalf("control URL = %q; a fresh machine guard could not read its local access domain", request.ControlURL)
	}
	if !request.EnrollmentPending || request.UID != 1000 || request.Executable != "/home/tester/pb" || request.Force {
		t.Fatalf("unbound request changed shape: %+v", request)
	}
}

// `pb update` on an install whose enrollment is pending installs the signed bundle through the supplied-install
// transaction. The pending record is re-pointed at the new slot and stays pending, so the enrollment commit that follows
// accepts the new binary (journal source == request source) and refuses a stale commit of the old one.
func TestUpdatingAPendingInstallKeepsItPendingAtTheNewSlotAndTheCommitVerifiesIt(t *testing.T) {
	oldSource, newSource := testSource("dev-old", "a"), testSource("dev-new", "b")
	update := unboundSuppliedRequest(Request{Schema: SchemaV1, Platform: "linux", User: "tester", UID: 1000, GID: 1000, Group: "tester", Home: "/home/tester", Executable: "/pb", Source: newSource})
	if !update.EnrollmentPending || update.Source != newSource {
		t.Fatalf("update of a pending install = %+v", update)
	}
	journal := installJournal{Stage: "services_started", Source: update.Source}
	if err := checkPendingInstallation(journal, Request{Schema: SchemaV1, Source: newSource}); err != nil {
		t.Fatalf("the enrollment commit refused the updated slot: %v", err)
	}
	if err := checkPendingInstallation(journal, Request{Schema: SchemaV1, Source: oldSource}); err == nil {
		t.Fatal("a stale enrollment commit of the replaced binary was accepted")
	}
}

// `pb install` of an official build over a canary or dev install (no descriptor) was refused with
// "TUF target descriptor" (anvit canary 2026-12-05): the bound request kept the empty descriptor.
func TestOfficialInstallOverCustomInstallGetsItsOwnDescriptor(t *testing.T) {
	previousRelease := buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultReleaseURL = previousRelease })
	buildinfo.DefaultReleaseURL = "https://releases.example.test/downloads/"
	previous := Request{Schema: SchemaV1, Platform: runtime.GOOS, Source: testSource("2026.12.02.1-canary", "a")}
	official := testSource("2026.12.05.2", "b")
	official.Distribution = installsource.Official
	request := boundSuppliedRequest(previous, Request{Executable: "/pb", Source: official})
	if err := bootstrap.VerifyArtifactTarget(request.Artifact); err != nil || request.Artifact.Platform != runtime.GOOS || request.Artifact.Version != official.Version {
		t.Fatalf("descriptor = %+v (%v)", request.Artifact, err)
	}
	if again := boundSuppliedRequest(request, Request{Executable: "/pb", Source: official}); again.Artifact != request.Artifact {
		t.Fatalf("official over official changed the descriptor: %+v", again.Artifact)
	}
}
