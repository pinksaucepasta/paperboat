package dnsrecords

import (
	"fmt"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

var secretFiles = struct {
	sync.Mutex
	open map[string]*os.File
}{open: map[string]*os.File{}}

// secretFile is a path to read content from, for a module that takes only a file. It is in memory, for this process alone, and
// stays until the process ends: one for each content.
func secretFile(content string) (string, error) {
	secretFiles.Lock()
	defer secretFiles.Unlock()
	file := secretFiles.open[content]
	if file == nil {
		fd, err := unix.MemfdCreate("paperboat-dns-key", unix.MFD_CLOEXEC)
		if err != nil {
			return "", err
		}
		file = os.NewFile(uintptr(fd), "paperboat-dns-key")
		if _, err := file.WriteString(content); err != nil {
			file.Close()
			return "", err
		}
		secretFiles.open[content] = file
	}
	return fmt.Sprintf("/proc/self/fd/%d", file.Fd()), nil
}
