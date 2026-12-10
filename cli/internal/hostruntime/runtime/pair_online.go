//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// pairStateFileLimit bounds what pairing reads of a receipt or boot record (both are well under 1 KiB).
const pairStateFileLimit = 4096

// serverHeartbeatMaxAge is how old a receipt may be and still count: two heartbeats, so a running host always has
// one, while a receipt left by a host whose boot record was since reset (generation back to 0) does not count.
const serverHeartbeatMaxAge = 2 * runtimeObservationHeartbeat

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
	if boot.Schema != workerBootSchemaV1 || boot.OSBootID == "" || boot.Generation < 1 || boot.StartedAt.IsZero() {
		return 0, ErrProductionInvalid
	}
	return boot.Generation, nil
}

// ServerHeartbeatAfter reports whether the control plane accepted a runtime observation from a hostd of this build
// (reporter_version) newer than generation, within serverHeartbeatMaxAge. The server marks the machine online in that
// same request (server metering.RecordRuntimeObservation), so true means the server sees the new host online.
// Generations order hosts, not clocks: the old host's last (goodbye) receipt can land after pairing restarted it. The
// age bound only refuses old receipts: a clock stepped back cannot pass an old host, and one stepped forward stalls at
// most until the next heartbeat rewrites the receipt. No receipt is false.
func ServerHeartbeatAfter(stateRoot string, generation uint64) (bool, error) {
	var receipt serverHeartbeatReceipt
	found, err := readPairStateFile(ServerHeartbeatReceiptPath(stateRoot), &receipt)
	if err != nil || !found {
		return false, err
	}
	return receipt.Schema == serverHeartbeatSchema && receipt.WorkerGeneration > generation &&
		receipt.ReporterVersion == buildinfo.Version && time.Since(receipt.AcceptedAt) <= serverHeartbeatMaxAge, nil
}

// readPairStateFile decodes a small JSON file of the login user's runtime state, which a pb pair running as root or
// elevated reads: openPairStateFile neither follows a link nor blocks on a FIFO, the read is bounded, and the decode is
// strict (no unknown fields or trailing data), as loadWorkerBoot decodes the same durable state.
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
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var extra json.RawMessage
	if decoder.Decode(target) != nil || decoder.Decode(&extra) != io.EOF {
		return false, fmt.Errorf("%s: %w", path, ErrProductionInvalid)
	}
	return true, nil
}
