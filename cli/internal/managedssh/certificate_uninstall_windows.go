package managedssh

import "os"

func certificateDirectoryOwnedBy(directory string, _ os.FileInfo, _ uint32) bool {
	return !windowsReparsePoint(directory)
}
