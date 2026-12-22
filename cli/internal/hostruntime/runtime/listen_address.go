//go:build darwin || linux || windows

package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeport"
)

// ListenAddressEnv carries the runtime's loopback address: hostd sets it to the address its host uses, and the
// worker it starts serves there.
const ListenAddressEnv = "PAPERBOAT_RUNTIME_LISTEN_ADDRESS"

// chooseListenAddress is the loopback address a fresh hostd serves on: the one this machine used last while it is
// free (open terminals carry it in their environment), else the account's first free candidate. Another Paperboat
// or any other program can hold a port at every start, not only while pairing, so hostd chooses and nothing else.
// The port is bound a moment later; losing it in between ends this hostd, and the next start chooses again.
func chooseListenAddress(stateRoot, seed string) (string, error) {
	candidates := runtimeport.Candidates(seed)
	if last := RecordedListenAddress(stateRoot); slices.Contains(candidates, last) {
		candidates = append([]string{last}, candidates...)
	}
	for _, address := range candidates {
		listener, err := net.Listen("tcp4", address)
		if addressBusy(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("check Paperboat runtime listener %s: %w", address, err)
		}
		return address, listener.Close()
	}
	return "", errors.New("every local port Paperboat tries is in use; close the programs using them")
}

// RecordedListenAddress is the address this machine's last worker served on (writeWorkerLocal), or "".
func RecordedListenAddress(stateRoot string) string {
	var local struct {
		ListenAddress string `json:"listen_address"`
	}
	body, err := os.ReadFile(filepath.Join(stateRoot, "runtime", "worker-local.json"))
	if err != nil || json.Unmarshal(body, &local) != nil || !LoopbackAddress(local.ListenAddress) {
		return ""
	}
	return local.ListenAddress
}
