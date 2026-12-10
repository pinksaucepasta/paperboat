//go:build linux

package rootupdate

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// remoteFileSystems are the file systems (statfs f_type) whose reads another machine or a login user's process
// answers, so an open or read there can stall root indefinitely.
var remoteFileSystems = map[uint32]string{
	unix.FUSE_SUPER_MAGIC: "FUSE", unix.NFS_SUPER_MAGIC: "NFS", unix.SMB_SUPER_MAGIC: "SMB", unix.CIFS_SUPER_MAGIC: "SMB",
	unix.SMB2_SUPER_MAGIC: "SMB", unix.V9FS_MAGIC: "9p", unix.CEPH_SUPER_MAGIC: "Ceph", unix.AFS_SUPER_MAGIC: "AFS",
	unix.CODA_SUPER_MAGIC: "Coda",
}

// checkLocalFileSystem refuses an opened file on a network or user-served file system (fstatfs of the handle), as
// Windows refuses anything but a fixed drive.
func checkLocalFileSystem(file *os.File) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil {
		return err
	}
	return localFileSystem(uint32(stat.Type))
}

func localFileSystem(kind uint32) error {
	if name, remote := remoteFileSystems[kind]; remote {
		return remoteFileSystemError(name)
	}
	return nil
}

// mountInfoPath is the kernel's list of this process's mounts; tests point it elsewhere.
var mountInfoPath = "/proc/self/mountinfo"

// systemMounts lists this process's mounts from mountinfo, in mount order. Only procfs is read, so no mounted file
// system is asked anything. A mountinfo that cannot be read lists none: the post-open fstatfs and the update's
// deadline still apply.
func systemMounts() []mount {
	info, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return nil
	}
	return parseMountInfo(string(info))
}

// parseMountInfo reads each line's mount point (escapes undone) and the type after the "-" separator; a malformed
// line is skipped.
func parseMountInfo(info string) []mount {
	var mounts []mount
	for _, line := range strings.Split(info, "\n") {
		// id parent major:minor root mount-point options [optional fields...] - type source super-options
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		separator := slices.Index(fields[6:], "-") + 6
		if separator < 6 || separator+1 >= len(fields) {
			continue
		}
		point, ok := unescapeMountField(fields[4])
		if !ok || !strings.HasPrefix(point, "/") {
			continue
		}
		mounts = append(mounts, mount{point: point, kind: fields[separator+1]})
	}
	return mounts
}

// unescapeMountField undoes mountinfo's octal escapes (\040 space, \011 tab, \012 newline, \134 backslash).
func unescapeMountField(field string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] != '\\' {
			out.WriteByte(field[i])
			continue
		}
		if i+4 > len(field) {
			return "", false
		}
		value, err := strconv.ParseUint(field[i+1:i+4], 8, 8)
		if err != nil {
			return "", false
		}
		out.WriteByte(byte(value))
		i += 3
	}
	return out.String(), true
}

// remoteMountType: FUSE (any fuse.* or fuseblk), NFS, SMB/CIFS, 9p, Ceph, AFS and Coda mount types.
func remoteMountType(kind string) bool {
	base, _, _ := strings.Cut(kind, ".")
	switch base {
	case "fuse", "fuseblk", "nfs", "nfs4", "cifs", "smb3", "smbfs", "9p", "ceph", "afs", "coda":
		return true
	}
	return false
}

// samePoint: Linux mount points are compared exactly.
func samePoint(mountPoint, path string) bool { return mountPoint == path }
