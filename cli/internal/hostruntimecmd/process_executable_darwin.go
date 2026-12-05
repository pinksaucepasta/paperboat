package hostruntimecmd

import (
	"bytes"
	"errors"

	"golang.org/x/sys/unix"
)

// processExecutable reads the executable path kern.procargs2 records after argc (proc_pidpath without cgo).
func processExecutable(pid int) (string, error) {
	args, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	if len(args) < 5 {
		return "", errors.New("kern.procargs2 is too short")
	}
	path, _, found := bytes.Cut(args[4:], []byte{0})
	if !found || len(path) == 0 {
		return "", errors.New("kern.procargs2 has no executable path")
	}
	return string(path), nil
}

// processUnit: launchd jobs are not told apart here; a stray is identified by its executable alone.
func processUnit(int) string { return "" }
