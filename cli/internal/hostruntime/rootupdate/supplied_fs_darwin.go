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
// A full buffer may have missed a mount made meanwhile, so it grows until the table fits (up to maxMounts). A table
// that cannot be read lists none: the post-open fstatfs and the update's deadline still apply.
func systemMounts() []mount {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || count <= 0 {
		return nil
	}
	for size := count + 8; size <= maxMounts; size *= 2 {
		table := make([]unix.Statfs_t, size)
		count, err = unix.Getfsstat(table, unix.MNT_NOWAIT)
		if err != nil {
			return nil
		}
		if count < size {
			mounts := make([]mount, 0, count)
			for _, entry := range table[:count] {
				mounts = append(mounts, mount{point: unix.ByteSliceToString(entry.Mntonname[:]), kind: unix.ByteSliceToString(entry.Fstypename[:])})
			}
			return mounts
		}
	}
	return nil
}

// maxMounts bounds the mount table read (about 2 KiB an entry).
const maxMounts = 4096

// dataVolume is where macOS mounts the data volume; its folders also appear at / (firmlinks), so a mount at
// /System/Volumes/Data/<x> is also at /<x>.
const dataVolume = "/System/Volumes/Data"

// samePoint: APFS names are case-insensitive, and a mount on the data volume is also reached through its firmlink.
func samePoint(mountPoint, path string) bool {
	if strings.EqualFold(mountPoint, path) {
		return true
	}
	rest, ok := cutPrefixFold(mountPoint, dataVolume)
	return ok && strings.HasPrefix(rest, "/") && strings.EqualFold(rest, path)
}

func cutPrefixFold(value, prefix string) (string, bool) {
	if len(value) < len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return value, false
	}
	return value[len(prefix):], true
}
