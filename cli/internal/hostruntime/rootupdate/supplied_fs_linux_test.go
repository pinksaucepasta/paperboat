//go:build linux

package rootupdate

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A file on FUSE, NFS, SMB/CIFS, 9p, Ceph, AFS or Coda is refused; local disks and tmpfs are not. The f_type values go
// through localFileSystem: no FUSE or network mount is available in CI, so a real one is not exercised; a real local
// file goes through checkLocalFileSystem's fstatfs.
func TestLocalFileSystemRefusesNetworkAndUserServedFileSystems(t *testing.T) {
	for kind, refused := range map[uint32]bool{
		unix.FUSE_SUPER_MAGIC: true, unix.NFS_SUPER_MAGIC: true, unix.SMB_SUPER_MAGIC: true, unix.CIFS_SUPER_MAGIC: true,
		unix.SMB2_SUPER_MAGIC: true, unix.V9FS_MAGIC: true, unix.CEPH_SUPER_MAGIC: true, unix.AFS_SUPER_MAGIC: true,
		unix.CODA_SUPER_MAGIC: true,
		unix.EXT4_SUPER_MAGIC: false, unix.XFS_SUPER_MAGIC: false, unix.BTRFS_SUPER_MAGIC: false, unix.TMPFS_MAGIC: false,
		unix.OVERLAYFS_SUPER_MAGIC: false,
	} {
		if err := localFileSystem(kind); (err != nil) != refused {
			t.Errorf("f_type %#x: err = %v, want refused %v", kind, err, refused)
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
