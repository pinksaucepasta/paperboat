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
