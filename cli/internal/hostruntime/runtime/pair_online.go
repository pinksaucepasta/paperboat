//go:build darwin || linux || windows

package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// pairStateFileLimit bounds what pairing reads of a receipt or boot record (both are well under 1 KiB).
const pairStateFileLimit = 4096

// ServerHeartbeatReceiptPath is where hostd records the control plane's last accepted runtime observation.
func ServerHeartbeatReceiptPath(stateRoot string) string {
	return filepath.Join(stateRoot, "runtime", "server-heartbeat.json")
}

// WorkerGeneration is the generation of the last hostd that started on this state (each start records the next
// one), 0 when none ever started. Pairing reads it once the old host has stopped: a receipt only a newer hostd wrote
// proves the new host is online.
func WorkerGeneration(stateRoot string) (uint64, error) {
	var boot workerBootState
	found, err := readPairStateFile(filepath.Join(stateRoot, "runtime", "worker-boot.json"), &boot)
	if err != nil || !found {
		return 0, err
	}
	if boot.Schema != workerBootSchemaV1 {
		return 0, ErrProductionInvalid
	}
	return boot.Generation, nil
}

// ServerHeartbeatAfter reports whether the control plane accepted a runtime observation from a hostd newer than
// generation. The server marks the machine online in that same request (server metering.RecordRuntimeObservation), so
// true means the server sees the new host online. Generations, not clocks: the old host's last (goodbye) receipt can
// land after pairing restarted it, and a stepped clock must neither pass nor stall the check. No receipt is false.
func ServerHeartbeatAfter(stateRoot string, generation uint64) (bool, error) {
	var receipt serverHeartbeatReceipt
	found, err := readPairStateFile(ServerHeartbeatReceiptPath(stateRoot), &receipt)
	if err != nil || !found {
		return false, err
	}
	return receipt.Schema == serverHeartbeatSchema && receipt.WorkerGeneration > generation, nil
}

// readPairStateFile decodes a small JSON file of the login user's runtime state, which a pb pair running as root or
// elevated reads: openPairStateFile neither follows a link nor blocks on a FIFO, and the read is bounded.
func readPairStateFile(path string, target any) (bool, error) {
	file, err := openPairStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, pairStateFileLimit+1))
	if err != nil {
		return false, err
	}
	if len(body) > pairStateFileLimit {
		return false, fmt.Errorf("%s is larger than %d bytes", path, pairStateFileLimit)
	}
	return true, json.Unmarshal(body, target)
}
