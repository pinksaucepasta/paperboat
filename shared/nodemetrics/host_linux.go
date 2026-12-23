//go:build linux

package nodemetrics

import (
	"errors"
	"os"
	"syscall"
)

// Sample reads the machine's usage now.
func (s *HostSampler) Sample() (HostUsage, error) {
	out := HostUsage{Disks: map[string]int{}}
	var text [4]string
	for i, path := range []string{"/proc/stat", "/proc/meminfo", "/proc/sys/fs/file-nr", "/proc/self/mountinfo"} {
		body, err := os.ReadFile(path)
		if err != nil {
			return out, err
		}
		text[i] = string(body)
	}
	var errs [3]error
	out.CPU, errs[0] = s.cpu(text[0])
	out.Memory, errs[1] = parseMemory(text[1])
	out.Files, errs[2] = parseFiles(text[2])
	for _, mount := range parseMounts(text[3]) {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(mount, &stat); err != nil {
			continue // a mount that hangs dead says nothing about the disks
		}
		used := stat.Blocks - stat.Bfree
		out.Disks[mount] = percentOf(used, used+stat.Bavail) // as df counts it: without the blocks kept for root
	}
	return out, errors.Join(errs[:]...)
}
