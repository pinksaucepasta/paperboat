//go:build darwin || linux

package pty

import (
	"os"
	"time"
)

func writeInput(file *os.File, data []byte, timeout time.Duration) (int, error) {
	if err := file.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return 0, err
	}
	defer file.SetWriteDeadline(time.Time{})
	return file.Write(data)
}
