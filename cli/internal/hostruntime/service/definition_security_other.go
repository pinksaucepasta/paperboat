//go:build !windows

package service

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

func writeServiceDefinition(path string, data []byte, mode os.FileMode) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: mode, OwnerUID: -1, OwnerGID: -1})
}
