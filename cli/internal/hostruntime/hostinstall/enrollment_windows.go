//go:build windows

package hostinstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// maxWindowsEnrollment bounds the enrollment token (the host child reads at most 4 KiB from stdin).
const maxWindowsEnrollment = 2 << 10

// windowsEnrollment is root\enrollment.json: paperboatd's HostEnrollment (hostruntimecmd/paperboatd.go) and the
// account the administrator confirmed, which paperboatd checks and strips before the host child gets the rest.
type windowsEnrollment struct {
	Credential     string `json:"enrollment_credential"`
	MachineID      string `json:"machine_id,omitempty"`
	OwnerAccountID string `json:"owner_account_id"`
	OwnerEmail     string `json:"owner_email"`
}

// WindowsEnrollmentFile is root\enrollment.json. root\ is SYSTEM and Administrators only (PrepareWindowsStateDirs),
// so only the elevated installer writes it and only paperboatd reads it.
func WindowsEnrollmentFile() string { return filepath.Join(statedir.RootDir(), "enrollment.json") }

func writeWindowsEnrollment(credential, machineID, owner, email string) error {
	data, err := json.Marshal(windowsEnrollment{Credential: credential, MachineID: machineID, OwnerAccountID: owner, OwnerEmail: email})
	if err != nil {
		return err
	}
	return atomicfile.Write(WindowsEnrollmentFile(), data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// ReadWindowsEnrollment reads root\enrollment.json, nil when there is none. It stays until a host child confirms the
// enrollment (RemoveWindowsEnrollment): a first enrollment that fails (server slow or unreachable) is retried by the
// next host child or paperboatd start instead of leaving the machine signed out for good. The file must be a plain
// file (no link) of bounded size; an unusable one is removed.
func ReadWindowsEnrollment() ([]byte, error) {
	path := WindowsEnrollmentFile()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data, err := readWindowsEnrollment(path, info)
	if err != nil {
		_ = os.Remove(path)
	}
	return data, err
}

// RemoveWindowsEnrollment deletes root\enrollment.json once a host child enrolled with it (or was enrolled already).
func RemoveWindowsEnrollment() error {
	if err := os.Remove(WindowsEnrollmentFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readWindowsEnrollment(path string, info os.FileInfo) ([]byte, error) {
	if !info.Mode().IsRegular() || isReparsePoint(path) {
		return nil, fmt.Errorf("%s is not a plain file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4<<10+1))
	if err != nil {
		return nil, err
	}
	var record windowsEnrollment
	if len(data) > 4<<10 || json.Unmarshal(data, &record) != nil || record.Credential == "" || len(record.Credential) > maxWindowsEnrollment {
		return nil, fmt.Errorf("%s is not a valid enrollment", path)
	}
	return data, nil
}
