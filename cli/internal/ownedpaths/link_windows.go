package ownedpaths

import (
	"os"

	"golang.org/x/sys/windows"
)

// IsLink reports whether the entry at path leads somewhere else (a symbolic link or a junction).
func IsLink(path string, info os.FileInfo) (bool, error) {
	if info.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		return false, err
	}
	return attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}
