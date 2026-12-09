//go:build darwin

package rootupdate

import (
	"fmt"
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
	switch {
	case kind == "nfs", kind == "smbfs", kind == "afpfs", kind == "webdav", strings.Contains(kind, "fuse"):
		return fmt.Errorf("the file is on a %s file system; copy it to a local disk first", kind)
	}
	return nil
}

// checkMount: macOS has no mountinfo to read without asking the file system; the post-open fstatfs and the update's
// deadline apply.
func checkMount(string) error { return nil }
