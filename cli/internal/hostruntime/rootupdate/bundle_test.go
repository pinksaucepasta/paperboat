package rootupdate

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// bundleFake replaces the signed-proof import: it stages artifact in the destination, as bootstrap does, and answers
// a valid signed index for version (signedIndex) whose pb target is signed (length, digest) for signed.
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
		index := signedIndex(t, f.version, f.signed, nil)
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
	h := setup(t, newVersion) // the bundle carries the running release: only force installs it
	fake := &bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}
	fake.install(t)
	fake.proofErr = errors.New("signature threshold not met")
	h.refuse(bundlePath(t), true, ErrInvalidSupplied)
	fake.proofErr, fake.artifact = nil, []byte("other bytes!!!")
	h.refuse(bundlePath(t), true, ErrInvalidRelease)
	fake.artifact = fake.signed
	h.refuse(bundlePath(t), false, ErrNotNewer)
	if _, err := New(h.deps).ApplySupplied(context.Background(), bundlePath(t), true); err != nil {
		t.Fatalf("force did not install the same release: %v", err)
	}
	h.waitExit()
}

func TestBundleMadeForOtherOSReadsTheExecutableMagic(t *testing.T) {
	write := func(artifact []byte) string {
		path := filepath.Join(t.TempDir(), "x.pb-update")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		archive := tar.NewWriter(file)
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
		return path
	}
	elf, pe, macho := write([]byte("\x7fELF....")), write([]byte("MZ......")), write([]byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0})
	for _, tc := range []struct {
		path, current, made string
		other               bool
	}{
		{elf, "windows", "linux", true}, {elf, "linux", "linux", false}, {pe, "darwin", "windows", true}, {pe, "windows", "windows", false},
		{macho, "linux", "darwin", true}, {macho, "darwin", "darwin", false}, {write([]byte("????....")), "linux", "", false},
	} {
		if made, other := bundleMadeForOtherOS(tc.path, tc.current); made != tc.made || other != tc.other {
			t.Errorf("bundle made on %q, on %s: got (%q,%v)", tc.made, tc.current, made, other)
		}
	}
	if made, other := bundleMadeForOtherOS(filepath.Join(t.TempDir(), "missing"), "linux"); made != "" || other {
		t.Errorf("a missing bundle must be left to the signature checks, got (%q,%v)", made, other)
	}
}

// A bundle whose reader is stuck keeps its copy in update/supplied: a second request is refused without touching it,
// and the reader removes the copy itself once its file system answers.
func TestApplySuppliedBundleLeavesAStuckReadersCopyAlone(t *testing.T) {
	h := setup(t, oldVersion)
	fake := &bundleFake{version: newVersion, artifact: []byte("bundled binary"), signed: []byte("bundled binary")}
	fake.install(t)
	answer := make(chan struct{})
	opened := stallSupplied(t, "read", answer)
	u := New(h.deps)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := u.ApplySupplied(ctx, bundlePath(t), false); !errors.Is(err, ErrFileSystemTimeout) {
		t.Fatalf("err = %v, want %v", err, ErrFileSystemTimeout)
	}
	copies := updatePath(suppliedName)
	before, err := os.ReadDir(copies)
	if err != nil || len(before) != 1 {
		t.Fatalf("the stuck reader's copy is not in update/supplied: %v, %v", before, err)
	}
	if _, err := u.ApplySupplied(context.Background(), bundlePath(t), false); !errors.Is(err, ErrSuppliedStuck) {
		t.Fatalf("second request while the reader is blocked: err = %v, want %v", err, ErrSuppliedStuck)
	}
	if after, err := os.ReadDir(copies); err != nil || len(after) != 1 || after[0].Name() != before[0].Name() {
		t.Fatalf("the second request touched the stuck reader's copy: %v, %v", after, err)
	}
	close(answer)
	if err := <-opened; err != nil {
		t.Fatalf("the bundle did not open: %v", err)
	}
	waitReaderDone(t, u)
	if entries, err := os.ReadDir(copies); err != nil || len(entries) != 0 {
		t.Fatalf("the reader left its copy: %v, %v", entries, err)
	}
}
