//go:build darwin

package rootupdate

import (
	"os"
	"path/filepath"
	"testing"
)

// A file on NFS, SMB, AFP, WebDAV or any FUSE is refused; APFS and HFS+ are not. The names go through
// localFileSystem (no such mount in CI); a real local file goes through checkLocalFileSystem's fstatfs.
func TestLocalFileSystemRefusesNetworkAndUserServedFileSystems(t *testing.T) {
	for kind, refused := range map[string]bool{
		"nfs": true, "smbfs": true, "afpfs": true, "webdav": true, "macfuse": true, "osxfuse": true, "fusefs": true,
		"apfs": false, "hfs": false,
	} {
		if err := localFileSystem(kind); (err != nil) != refused {
			t.Errorf("%s: err = %v, want refused %v", kind, err, refused)
		}
	}
	path := filepath.Join(tempDir(t), "local")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := checkLocalFileSystem(file); err != nil {
		t.Fatalf("a file on the test's local disk was refused: %v", err)
	}
}

// The real mount table lists /; mount points match case-insensitively (APFS) and through the data volume's
// firmlinks (/System/Volumes/Data/<x> is also /<x>).
func TestSystemMountsListsRootAndMatchesLikeAPFS(t *testing.T) {
	mounts := systemMounts()
	root := false
	for _, m := range mounts {
		root = root || m.point == "/"
	}
	if !root {
		t.Fatalf("/ is not in the mount table: %v", mounts)
	}
	for _, tc := range []struct {
		point, path string
		same        bool
	}{
		{"/Volumes/Fuse", "/volumes/fuse", true}, {"/System/Volumes/Data/Users/bob/mnt", "/Users/bob/mnt", true},
		{"/system/volumes/data/opt/x", "/opt/x", true}, {"/System/Volumes/Data/Users/bob/mnt", "/System/Volumes/Data/Users/bob/mnt", true},
		{"/System/Volumes/Data", "/", false}, {"/System/Volumes/DataX/a", "/X/a", false}, {"/Volumes/a", "/Volumes/ab", false},
	} {
		if got := samePoint(tc.point, tc.path); got != tc.same {
			t.Errorf("samePoint(%q, %q) = %v, want %v", tc.point, tc.path, got, tc.same)
		}
	}
	if got := remoteMountAt([]mount{{"/System/Volumes/Data/Users/bob/mnt", "macfuse"}}, "/users/bob/mnt"); got != "macfuse" {
		t.Fatalf("a FUSE mount reached through the firmlink, in other case: %q", got)
	}
}
