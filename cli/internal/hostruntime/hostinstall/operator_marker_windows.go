package hostinstall

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// windowsOperatorMarkerDACL: SYSTEM and Administrators full, Users read only, no inheritance. Only the account name
// is public; the protected runtime record stays readable by its owner alone.
const windowsOperatorMarkerDACL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"

// WindowsOperatorMarkerPath names the installed operator account for every local user (pb's operator gate).
func WindowsOperatorMarkerPath() string {
	return filepath.Join(WindowsProgramDataRoot(), "operator.json")
}

type windowsOperatorMarker struct {
	Account string `json:"account"`
}

func validOperatorAccount(account string) bool {
	if account == "" || len(account) > 256 {
		return false
	}
	return strings.IndexFunc(account, func(r rune) bool { return unicode.IsControl(r) }) < 0
}

func windowsOperatorMarkerBody(account string) ([]byte, error) {
	if !validOperatorAccount(account) {
		return nil, ErrInvalidRequest
	}
	return json.Marshal(windowsOperatorMarker{Account: account})
}

func windowsSIDAccountName(sidText string) (string, error) {
	sid, err := windows.StringToSid(sidText)
	if err != nil {
		return "", err
	}
	name, domain, _, err := sid.LookupAccount("")
	if err != nil {
		return "", err
	}
	if domain != "" {
		return domain + `\` + name, nil
	}
	return name, nil
}

// writeWindowsOperatorMarker writes root\operator.json for ownerSID in the privileged step that writes the record.
// The marker only names the account in another user's refusal, so an account Windows cannot name (a domain account
// while its controller is unreachable) gets none instead of a failed install.
func writeWindowsOperatorMarker(root, ownerSID string) error {
	path := filepath.Join(root, "operator.json")
	account, err := windowsSIDAccountName(ownerSID)
	if err != nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	body, err := windowsOperatorMarkerBody(account)
	if err != nil {
		return err
	}
	return windowssecurity.WithRestorePrivilege(func() error {
		return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:SY" + windowsOperatorMarkerDACL})
	})
}

// ReadWindowsOperatorMarker returns the operator account name, or an error when the marker is missing or invalid.
func ReadWindowsOperatorMarker() (string, error) {
	file, err := os.Open(WindowsOperatorMarkerPath())
	if err != nil {
		return "", err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 4<<10))
	if err != nil {
		return "", err
	}
	var marker windowsOperatorMarker
	if err := json.Unmarshal(body, &marker); err != nil || !validOperatorAccount(marker.Account) {
		return "", errors.Join(ErrInvalidRequest, err)
	}
	return marker.Account, nil
}
