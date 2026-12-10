package statedir

import "os"

// ownedByCaller: user\'s protected DACL (Ensure) decides who may change it on Windows.
func ownedByCaller(os.FileInfo) bool { return true }
