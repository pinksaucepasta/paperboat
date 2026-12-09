package statedir

import (
	"fmt"
	"path/filepath"
	"strings"
)

// userRelative is path relative to UserDir(); it must be strictly inside it.
func userRelative(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	rel, err := filepath.Rel(UserDir(), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s is not inside %s", path, UserDir())
	}
	return rel, nil
}
