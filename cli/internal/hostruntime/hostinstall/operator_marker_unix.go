//go:build darwin || linux

package hostinstall

import (
	"encoding/json"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// OperatorMarkerPath is the public record of the installed operator account (root-owned 0644 in the root-owned
// runtime state directory) that pb's operator gate reads without root. It exists from install, before pairing
// creates the hostd token; uninstall's state purge removes it with that directory.
func OperatorMarkerPath() string { return operatorMarkerPathIn(platformPaths().runtimeState) }

func operatorMarkerPathIn(runtimeState string) string {
	return filepath.Join(runtimeState, "operator.json")
}

type operatorMarker struct {
	Account string `json:"account"`
	UID     int    `json:"uid"`
}

func operatorMarkerBody(account string, uid int) ([]byte, error) {
	if account == "" || len(account) > 256 || uid < 0 {
		return nil, ErrInvalidRequest
	}
	return json.Marshal(operatorMarker{Account: account, UID: uid})
}

// writeOperatorMarker records request's account in the runtime state directory, root-owned 0644.
func writeOperatorMarker(runtimeState string, request Request) error {
	body, err := operatorMarkerBody(request.User, request.UID)
	if err != nil {
		return err
	}
	if err := secureRootDirectory(runtimeState, 0o755); err != nil {
		return err
	}
	return atomicfile.Write(operatorMarkerPathIn(runtimeState), body, atomicfile.Options{Mode: 0o644, OwnerUID: 0, OwnerGID: 0})
}
