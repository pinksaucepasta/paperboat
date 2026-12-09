//go:build linux

package rootupdate

import (
	"fmt"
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
		return fmt.Errorf("the file is on a %s file system; copy it to a local disk first", name)
	}
	return nil
}

// mountInfoPath is the kernel's list of this process's mounts; tests point it elsewhere.
var mountInfoPath = "/proc/self/mountinfo"

// checkMount refuses path, before anything opens or stats it, when the mount that holds it is a network or
// user-served file system: the mount whose mount point is the longest prefix of the path's lexical form (the later
// of two at one point, which shadows the earlier), with its type from mountinfo. Only procfs is read, so no stalled
// FUSE daemon or share is asked. A mountinfo that cannot be read refuses nothing: the post-open fstatfs and the
// update's deadline still apply.
func checkMount(path string) error {
	info, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return nil
	}
	if kind := mountType(string(info), path); remoteMountType(kind) {
		return fmt.Errorf("the file is on a %s file system; copy it to a local disk first", kind)
	}
	return nil
}

// mountType is the file system type of the mount that holds path in mountinfo ("" when no line does); a malformed
// line is skipped.
func mountType(info, path string) string {
	best, kind := -1, ""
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
		if !ok || !strings.HasPrefix(point, "/") || len(point) < best {
			continue
		}
		if point == "/" || path == point || strings.HasPrefix(path, point+"/") {
			best, kind = len(point), fields[separator+1]
		}
	}
	return kind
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
