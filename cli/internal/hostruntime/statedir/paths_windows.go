//go:build windows

package statedir

import (
	"os"
	"path/filepath"
)

func platformBase() string {
	root := os.Getenv("ProgramData")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\ProgramData`
	}
	return filepath.Join(root, "Paperboat")
}

func platformRun() string { return filepath.Join(platformBase(), "run") }
