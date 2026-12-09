package rootupdate

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// bundleFake replaces the signed-proof import: it stages artifact in the destination, as bootstrap does, and answers
// an index for version, in an active rollout, whose pb target is signed (length, digest) for signed.
type bundleFake struct {
	version          string
	artifact, signed []byte
	proofErr         error
	state, dest      string
}

func (f *bundleFake) install(t *testing.T) {
	t.Helper()
	previous, url := importBundle, buildinfo.DefaultReleaseURL
	t.Cleanup(func() { importBundle, buildinfo.DefaultReleaseURL = previous, url })
	buildinfo.DefaultReleaseURL = "https://get.example.test"
	importBundle = func(_ context.Context, _, state, _, dest string, _ time.Time) (bootstrap.VerifiedBundle, error) {
		f.state, f.dest = state, dest
		if f.proofErr != nil {
			return bootstrap.VerifiedBundle{}, f.proofErr
		}
		staged := filepath.Join(dest, ".pb-bundle-test")
		if err := os.WriteFile(staged, f.artifact, 0o700); err != nil {
			return bootstrap.VerifiedBundle{}, err
		}
		sum := sha256.Sum256(f.signed)
		index := releaseindex.Index{Version: f.version, Platform: runtime.GOOS, Architecture: runtime.GOARCH, DeploymentPlan: &releasepolicy.Plan{RolloutState: releasepolicy.RolloutStateActive}, Targets: []releaseindex.Target{{
			Component: "pb", SHA256: hex.EncodeToString(sum[:]), Length: int64(len(f.signed)), Platform: runtime.GOOS, Architecture: runtime.GOARCH,
		}}}
		return bootstrap.VerifiedBundle{Index: index, ArtifactPath: staged}, nil
	}
}

// bundlePath is a trusted .pb-update file (its bytes are the fake import's to answer).
func bundlePath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(tempDir(t), "release.pb-update")
	if err := os.WriteFile(path, []byte("bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	trustOwner(t, path)
	return path
}

// An offline bundle installs the official release it carries through the one install path: its proof is checked in
// the update state's TUF index directory, it is unpacked in a private folder of the update state (removed after), the
// artifact is staged beside the binary and verified like a download, and
// the update is recorded as a release (a rollback marks it bad).
func TestApplySuppliedBundleInstallsTheSignedRelease(t *testing.T) {
	h := setup(t, oldVersion)
	fake := &bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}
	fake.install(t)
	if _, err := New(h.deps).ApplySupplied(context.Background(), bundlePath(t), false); err != nil {
		t.Fatal(err)
	}
	if got := h.read(h.binary); got != "bundled binary" {
		t.Fatalf("installed binary = %q", got)
	}
	if fake.state != filepath.Join(updatePath(tufName), "index") || fake.dest != filepath.Join(updatePath(tufName), "bundle") {
		t.Fatalf("proof state %q, unpacked in %q", fake.state, fake.dest)
	}
	if _, err := os.Lstat(fake.dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unpacked bundle was left in the update state: %v", err)
	}
	sum := sha256.Sum256([]byte("bundled binary"))
	pending, err := readPending()
	if err != nil || pending == nil || pending.To != newVersion || pending.Source != "" || pending.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(h.binary))
	for _, entry := range entries { // Windows also keeps the replaced pb.exe aside (pb.old-<version>.exe)
		if strings.HasPrefix(entry.Name(), ".pb") { // .pb.new-* (staged), .pb-bundle-* (imported)
			t.Fatalf("the imported artifact or staging was left beside the binary: %v", entries)
		}
	}
	h.waitExit()
}

// Nothing installed changes when the proof does not verify, the artifact is not the signed one, or the release is not
// newer (force installs that one, never the others).
func TestApplySuppliedBundleRefusesBeforeTouchingTheBinary(t *testing.T) {
	h := setup(t, oldVersion)
	fake := &bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}
	fake.install(t)
	fake.proofErr = errors.New("signature threshold not met")
	h.refuse(bundlePath(t), true, ErrInvalidSupplied)
	fake.proofErr, fake.artifact = nil, []byte("other bytes!!!")
	h.refuse(bundlePath(t), true, ErrInvalidRelease)
	fake.artifact, fake.version = fake.signed, oldVersion
	h.refuse(bundlePath(t), false, ErrNotNewer)
	h.reports(oldVersion)
	if _, err := New(h.deps).ApplySupplied(context.Background(), bundlePath(t), true); err != nil {
		t.Fatalf("force did not install the same release: %v", err)
	}
	h.waitExit()
}

func TestBundleMadeForOtherOSReadsTheExecutableMagic(t *testing.T) {
	write := func(artifact []byte) *bytes.Reader {
		var file bytes.Buffer
		archive := tar.NewWriter(&file)
		for name, body := range map[string][]byte{"metadata/root.json": []byte("{}"), "artifact": artifact} {
			if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(file.Bytes())
	}
	elf, pe, macho := write([]byte("\x7fELF....")), write([]byte("MZ......")), write([]byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0})
	for _, tc := range []struct {
		bundle        *bytes.Reader
		current, made string
		other         bool
	}{
		{elf, "windows", "linux", true}, {elf, "linux", "linux", false}, {pe, "darwin", "windows", true}, {pe, "windows", "windows", false},
		{macho, "linux", "darwin", true}, {macho, "darwin", "darwin", false}, {write([]byte("????....")), "linux", "", false},
	} {
		if made, other := bundleMadeForOtherOS(tc.bundle, tc.current); made != tc.made || other != tc.other {
			t.Errorf("bundle made on %q, on %s: got (%q,%v)", tc.made, tc.current, made, other)
		}
	}
	if made, other := bundleMadeForOtherOS(bytes.NewReader([]byte("not a tar")), "linux"); made != "" || other {
		t.Errorf("an unreadable bundle must be left to the signature checks, got (%q,%v)", made, other)
	}
}
