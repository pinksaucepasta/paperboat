package filetransfer

import (
	"context"
	"crypto/sha256"
	"errors"
	"github.com/google/uuid"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPrepareAcceptsArbitraryAndEmptyFilesThroughOneDescriptor(t *testing.T) {
	root := t.TempDir()
	paths := []string{filepath.Join(root, "empty"), filepath.Join(root, "archive.bin")}
	if err := os.WriteFile(paths[0], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[1], []byte{0, 1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	batch, err := Prepare(paths, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	if len(batch.Sources) != 2 || batch.Sources[0].Size != 0 || batch.Sources[1].Size != 4 || batch.Sources[0].Basename != "empty" {
		t.Fatalf("sources=%#v", batch.Sources)
	}
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	replacement := []byte("replacement")
	if err := os.WriteFile(paths[1], replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 4)
	if _, err := batch.Sources[1].Reader.Read(buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != string([]byte{0, 1, 2, 3}) {
		t.Fatalf("descriptor changed: %q", buffer)
	}
}

// A link named on the command line sends what it points to, under the link's name, like scp and cp.
func TestPrepareFollowsALinkArgumentAndSendsItsTarget(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "regular")
	if err := os.WriteFile(regular, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(regular, link); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	batch, err := Prepare([]string{link}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	if got := batch.Sources[0]; got.Basename != "link" || got.Size != 4 {
		t.Fatalf("source = %q %d", got.Basename, got.Size)
	}
	if _, err := Prepare([]string{filepath.Join(root, "dangling")}, Limits{}); err == nil {
		t.Fatal("a missing path was accepted")
	}
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "broken")); err != nil {
		t.Fatal(err)
	}
	if batch, err := Prepare([]string{filepath.Join(root, "broken")}, Limits{}); err == nil {
		_ = batch.Close()
		t.Fatal("a dangling link was accepted")
	}
}

// Names the receiver cannot store are sent under Rename's form; the original is kept for the notice.
func TestPrepareRenamesForTheReceiverInsideFoldersToo(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "CON.txt")
	folder := filepath.Join(root, "proj")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(folder, "aux"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "aux", "ok.txt"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	rename := func(name string) string {
		if name == "CON.txt" || name == "aux" {
			return "_" + name
		}
		return name
	}
	batch, err := Prepare([]string{file, folder}, Limits{Rename: rename})
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	if got := batch.Sources[0]; got.Basename != "_CON.txt" || got.OriginalName != "CON.txt" {
		t.Fatalf("file = %q from %q", got.Basename, got.OriginalName)
	}
	f := batch.Sources[1].Folder
	if strings.Join(f.Paths, "|") != "_aux|_aux/ok.txt" || len(f.Renamed) != 1 || f.Renamed[0] != (RenamedEntry{From: "aux", To: "_aux"}) {
		t.Fatalf("folder paths %q renamed %+v", f.Paths, f.Renamed)
	}
	data, err := io.ReadAll(batch.Sources[1].Reader)
	if err != nil || !strings.Contains(string(data), "_aux/ok.txt") {
		t.Fatalf("tar does not carry the renamed path: %v", err)
	}
}

func TestPrepareRejectsRelativeTraversalSymlinkMachineAndLimits(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "regular")
	if err := os.WriteFile(regular, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(root, "link")
	if err := os.Symlink(regular, symlink); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		paths  []string
		limits Limits
	}{
		{"relative", []string{"regular"}, Limits{}}, {"traversal", []string{root + string(filepath.Separator) + "x" + string(filepath.Separator) + ".." + string(filepath.Separator) + "regular"}, Limits{}}, {"size", []string{regular}, Limits{MaxFileBytes: 3}}, {"count", []string{regular, regular}, Limits{MaxBatchFiles: 1}}, {"batch", []string{regular}, Limits{MaxBatchBytes: 3}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if batch, err := Prepare(test.paths, test.limits); err == nil {
				_ = batch.Close()
				t.Fatal("accepted invalid source")
			}
		})
	}
}

func TestNewBatchIDIsUniquePerAction(t *testing.T) {
	first, err := NewBatchID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewBatchID()
	if err != nil {
		t.Fatal(err)
	}
	parsed, parseErr := uuid.Parse(strings.TrimPrefix(first, "batch_"))
	if first == second || parseErr != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || "batch_"+parsed.String() != first {
		t.Fatalf("batch IDs %q and %q", first, second)
	}
}

// Copies of one batch are read side by side, and only a folder whose names change for the receiver is hashed again.
func TestCopiesOfABatchAreReadApart(t *testing.T) {
	root := makeTree(t)
	same := func(name string) string { return name }
	batch, err := Prepare([]string{filepath.Join(root, "top.txt"), root}, Limits{Rename: same})
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	first, err := batch.Copy(same)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	renamed, err := batch.Copy(func(name string) string { return strings.Replace(name, "CON", "_CON", 1) })
	if err != nil {
		t.Fatal(err)
	}
	defer renamed.Close()
	for i, source := range first.Sources {
		half := make([]byte, 2)
		if _, err := io.ReadFull(source.Reader, half); err != nil {
			t.Fatal(err)
		}
		other := readAll(t, renamed.Sources[i]) // moves no other copy's position
		rest, err := io.ReadAll(source.Reader)
		if err != nil || sha256.Sum256(append(half, rest...)) != source.SHA256 || source.SHA256 != batch.Sources[i].SHA256 {
			t.Fatalf("%s: the copy differs from the batch (%v)", source.Basename, err)
		}
		if sha256.Sum256(other) != renamed.Sources[i].SHA256 || int64(len(other)) != renamed.Sources[i].Size {
			t.Fatalf("%s: the renamed copy does not match its digest", source.Basename)
		}
	}
	folder := renamed.Sources[1]
	if folder.SHA256 == batch.Sources[1].SHA256 || len(folder.Folder.Renamed) != 1 || !slices.Contains(tarNames(t, readAll(t, folder)), "_CON.txt") || len(batch.Sources[1].Folder.Renamed) != 0 {
		t.Fatalf("renamed folder: %+v", folder.Folder)
	}
}

// With Inside the item named is sent itself: a link on its way is refused, and one put there after the preparation, in
// its place or inside a folder, is not followed.
func TestPrepareInsideNeverSendsWhatALinkPointsTo(t *testing.T) {
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// tree is a folder holding mid/item/dir/a.txt and mid/file.
	tree := func(content string) string {
		top := t.TempDir()
		write(filepath.Join(top, "mid", "item", "dir", "a.txt"), content)
		write(filepath.Join(top, "mid", "file"), content)
		return top
	}
	outside := tree("secret") // the same tree and sizes, so only the link itself can stop a send
	link := func(inbox, at string) {
		path := filepath.Join(inbox, filepath.FromSlash(at))
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, filepath.FromSlash(at)), path); err != nil {
			t.Skip("no symbolic links here:", err)
		}
	}
	prepare := func(inbox, item string) *PreparedBatch {
		batch, err := PrepareInside(t.Context(), inbox, item, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = batch.Close() })
		return batch
	}
	read := func(source Source) (string, error) {
		if _, err := source.Reader.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		data, err := io.ReadAll(source.Reader)
		return string(data), err
	}

	for item, name := range map[string]string{"mid/file": "file", "mid/item": "item"} {
		inbox := tree("shared")
		if got := prepare(inbox, item).Sources[0].Basename; got != name {
			t.Fatalf("%s is sent as %q", item, got)
		}
		// The item itself, then a folder in the middle of its path.
		for _, at := range []string{item, "mid"} {
			inbox := tree("shared")
			link(inbox, at)
			var refused *NotSharedError
			if _, err := Prepare([]string{item}, Limits{Inside: inbox}); !errors.As(err, &refused) {
				t.Fatalf("%s with a link at %s = %v", item, at, err)
			}
			followed, err := Prepare([]string{filepath.Join(inbox, filepath.FromSlash(item))}, Limits{})
			if err != nil {
				t.Fatalf("a link a person names (%s at %s) = %v", item, at, err)
			}
			followed.Close()
		}
	}

	// A hidden file is a file like any other: named at any depth, and inside a folder.
	hidden := tree("shared")
	write(filepath.Join(hidden, ".env"), "top")
	write(filepath.Join(hidden, "mid", ".env"), "nested")
	write(filepath.Join(hidden, "mid", "item", ".env"), "within")
	for item, want := range map[string]string{".env": "top", "mid/.env": "nested"} {
		source := prepare(hidden, item).Sources[0]
		if got, err := read(source); err != nil || got != want || source.Basename != ".env" {
			t.Fatalf("%s: %q sent as %q, %v", item, got, source.Basename, err)
		}
	}
	if got, err := read(prepare(hidden, "mid/item").Sources[0]); err != nil || !strings.Contains(got, "within") {
		t.Fatalf("a hidden file inside a folder: %v", err)
	}

	inbox := tree("shared")
	batch := prepare(inbox, "mid/file")
	link(inbox, "mid/file")
	if got, err := read(batch.Sources[0]); err != nil || got != "shared" {
		t.Fatalf("a file swapped after the preparation: %q, %v", got, err)
	}

	for _, at := range []string{"mid", "mid/item", "mid/item/dir", "mid/item/dir/a.txt"} {
		inbox := tree("shared")
		batch := prepare(inbox, "mid/item")
		if got, err := read(batch.Sources[0]); err != nil || !strings.Contains(got, "shared") {
			t.Fatalf("an unchanged folder: %v", err)
		}
		link(inbox, at)
		var changed *SourceChangedError
		if got, err := read(batch.Sources[0]); !errors.As(err, &changed) || strings.Contains(got, "secret") {
			t.Fatalf("a link put at %s after the preparation: %v", at, err)
		}
	}
}

// Whoever waits for the hash is gone: a large item is not read to its end. Reading a prepared one goes on.
func TestPrepareInsideEndsWithItsContext(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{"dir", "dir/a.txt"} {
		ctx, cancel := context.WithCancel(t.Context())
		batch, err := PrepareInside(ctx, root, item, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		if _, err := io.ReadAll(batch.Sources[0].Reader); err != nil {
			t.Fatalf("%s: reading after the hash = %v", item, err)
		}
		if err := batch.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareInside(ctx, root, item, Limits{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: %v", item, err)
		}
	}
}
