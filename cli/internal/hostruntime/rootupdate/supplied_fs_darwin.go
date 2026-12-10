//go:build darwin

package rootupdate

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// checkLocalFileSystem refuses an opened file on a network or user-served file system (fstatfs of the handle: NFS,
// SMB, AFP, WebDAV, any FUSE), whose reads could stall root indefinitely, as Windows refuses anything but a fixed
// drive.
func checkLocalFileSystem(file *os.File) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil {
		return err
	}
	return localFileSystem(unix.ByteSliceToString(stat.Fstypename[:]))
}

func localFileSystem(kind string) error {
	if remoteMountType(kind) {
		return remoteFileSystemError(kind)
	}
	return nil
}

// remoteMountType: NFS, SMB, AFP, WebDAV and any FUSE (macfuse, osxfuse, fuse-t) file system types.
func remoteMountType(kind string) bool {
	return kind == "nfs" || kind == "smbfs" || kind == "afpfs" || kind == "webdav" || strings.Contains(kind, "fuse")
}

// systemMounts lists the mounted file systems from the kernel's own table without asking any of them (MNT_NOWAIT).
// A table that cannot be read lists none: the post-open fstatfs and the update's deadline still apply.
func systemMounts() []mount {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || count <= 0 {
		return nil
	}
	table := make([]unix.Statfs_t, count+8) // room for mounts made meanwhile
	count, err = unix.Getfsstat(table, unix.MNT_NOWAIT)
	if err != nil {
		return nil
	}
	mounts := make([]mount, 0, count)
	for _, entry := range table[:count] {
		mounts = append(mounts, mount{point: unix.ByteSliceToString(entry.Mntonname[:]), kind: unix.ByteSliceToString(entry.Fstypename[:])})
	}
	return mounts
}
