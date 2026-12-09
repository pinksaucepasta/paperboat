//go:build linux

package rootupdate

import (
	"os"
	"path/filepath"
	"strings"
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

// The mount that holds a path is the longest mount point that prefixes it (the later of two at one point), read from
// mountinfo with its escapes undone; malformed lines are skipped. Network and FUSE types are refused.
func TestMountTypeFindsTheMountThatHoldsThePath(t *testing.T) {
	info := strings.Join([]string{
		`22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw`,
		`30 22 0:40 / /mnt/fuse rw,nosuid shared:5 - fuse.sshfs user@host:/ rw,user_id=1000`,
		`31 30 8:1 /data /mnt/fuse/local rw - ext4 /dev/sda1 rw`,
		`32 22 0:41 / /mnt/nfs rw - nfs4 server:/export rw`,
		`33 22 0:42 / /mnt/smb rw - cifs //server/share rw`,
		`34 22 0:43 / /mnt/9p rw - 9p host rw`,
		`35 22 0:44 / /mnt/my\040share rw - fuse /dev/fuse rw`,
		`36 22 0:45 / /var/lib/docker/overlay2/x/merged rw shared:9 master:2 - overlay overlay rw,lowerdir=/a`,
		`37 22 8:2 / /mnt/fusex rw - ext4 /dev/sdb rw`,
		`not a mountinfo line`,
		`38 22 0:47 / /mnt/broken rw -`,
		`39 22 0:48 / /mnt/bad\04 rw - fuse /dev/fuse rw`,
		`40 22 0:49 / /mnt/stack rw - nfs server:/a rw`,
		`41 22 8:1 / /mnt/stack rw - ext4 /dev/sda1 rw`,
	}, "\n")
	for path, want := range map[string]string{
		"/mnt/fuse/a": "fuse.sshfs", "/mnt/fuse": "fuse.sshfs", "/mnt/fuse/local/a": "ext4", "/mnt/nfs/x": "nfs4",
		"/mnt/smb/x": "cifs", "/mnt/9p/x": "9p", "/mnt/my share/x": "fuse", "/var/lib/docker/overlay2/x/merged/a": "overlay",
		"/mnt/fusex/a": "ext4", "/mnt/fuser/a": "ext4", "/mnt/broken/a": "ext4", "/mnt/bad\x04/a": "ext4",
		"/mnt/stack/a": "ext4", "/root/pb": "ext4",
	} {
		if got := mountType(info, path); got != want {
			t.Errorf("%s: mount type %q, want %q", path, got, want)
		}
	}
	if got := mountType("", "/a"); got != "" {
		t.Errorf("empty mountinfo: %q", got)
	}
	for kind, refused := range map[string]bool{"fuse": true, "fuse.sshfs": true, "fuseblk": true, "nfs": true, "nfs4": true,
		"cifs": true, "smb3": true, "9p": true, "ceph": true, "afs": true, "coda": true, "ext4": false, "overlay": false,
		"tmpfs": false, "xfs": false, "": false} {
		if remoteMountType(kind) != refused {
			t.Errorf("%q: refused %v, want %v", kind, !refused, refused)
		}
	}
	previous := mountInfoPath
	t.Cleanup(func() { mountInfoPath = previous })
	mountInfoPath = filepath.Join(tempDir(t), "missing")
	if err := checkMount("/mnt/fuse/a"); err != nil {
		t.Fatalf("a missing mountinfo refused: %v", err)
	}
	mountInfoPath = filepath.Join(tempDir(t), "mountinfo")
	if err := os.WriteFile(mountInfoPath, []byte(info), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkMount("/mnt/fuse/a"); err == nil || !strings.Contains(err.Error(), "copy it to a local disk") {
		t.Fatalf("a file on FUSE: err = %v", err)
	}
	if err := checkMount("/mnt/fuse/local/a"); err != nil {
		t.Fatalf("a file on a local bind mount under FUSE: %v", err)
	}
}
