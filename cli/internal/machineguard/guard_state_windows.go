//go:build windows

package machineguard

import "github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"

func writeGuardState(path string, data []byte) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"})
}
