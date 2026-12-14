//go:build !windows

package config

import (
	"io/fs"
	"os"
	"strings"
)

// Test-only helpers (restored as _test.go files: the dead-code pass deleted
// the non-_test.go copies because -test=false reported them dead).
func credentialPermissionError(err error) bool {
	return strings.Contains(err.Error(), "0600")
}

func configTestFilePrivate(_ string, info fs.FileInfo) bool {
	return info != nil && info.Mode().Perm() == 0o600
}

func configTestPathsEqual(body, want string) bool {
	return strings.Contains(body, want)
}

func writeTestCredential(path, value string) error {
	return os.WriteFile(path, []byte(value), 0o644)
}
