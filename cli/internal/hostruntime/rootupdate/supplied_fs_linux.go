//go:build linux

package rootupdate

import (
	"fmt"
	"os"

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
