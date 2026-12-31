//go:build linux || darwin

package containers

import "syscall"

// diskSpace is the size of the filesystem that holds path and the space unprivileged writers may still use on it.
func diskSpace(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}
