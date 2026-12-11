//go:build windows

package localdaemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

var errUnsafeWindowsDaemonProcess = errors.New("unsafe Windows local daemon process identity")

const windowsDaemonOwnerSchema = "paperboat.windows-local-daemon-owner/v1"

type windowsDaemonOwnerRecord struct {
	Schema               string `json:"schema"`
	PID                  uint32 `json:"pid"`
	CreationTimeUnixNano int64  `json:"creation_time_unix_nano"`
	Executable           string `json:"executable"`
	ArgumentsSHA256      string `json:"arguments_sha256"`
}

func normalizedWindowsDaemonIdentity(executable string, arguments []string) (string, string, error) {
	executable = filepath.Clean(executable)
	if !validWindowsExecutable(executable) || len(arguments) < 2 {
		return "", "", errUnsafeWindowsDaemonProcess
	}
	normalized := append([]string(nil), arguments...)
	normalized[0] = strings.ToLower(executable)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", "", err
	}
	digest := sha256.Sum256(encoded)
	return strings.ToLower(executable), hex.EncodeToString(digest[:]), nil
}

func currentWindowsDaemonOwnerRecord() (windowsDaemonOwnerRecord, error) {
	executable, err := os.Executable()
	if err != nil {
		return windowsDaemonOwnerRecord{}, err
	}
	var created, exited, kernel, userTime windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &userTime); err != nil {
		return windowsDaemonOwnerRecord{}, err
	}
	normalizedExecutable, digest, err := normalizedWindowsDaemonIdentity(executable, os.Args)
	if err != nil {
		return windowsDaemonOwnerRecord{}, err
	}
	return windowsDaemonOwnerRecord{Schema: windowsDaemonOwnerSchema, PID: uint32(os.Getpid()), CreationTimeUnixNano: created.Nanoseconds(), Executable: normalizedExecutable, ArgumentsSHA256: digest}, nil
}

func writeWindowsDaemonOwnerRecord(path, ownerSID string, record windowsDaemonOwnerRecord) error {
	if err := validateWindowsDaemonOwnerRecord(record); err != nil {
		return err
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temporary := path + ".new"
	if err := removeWindowsOwnerRecord(temporary); err != nil {
		return err
	}
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := setWindowsLockACL(temporary, ownerSID); err != nil {
		return errors.Join(err, file.Close(), removeWindowsOwnerRecord(temporary))
	}
	_, writeErr := file.Write(encoded)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return errors.Join(writeErr, syncErr, closeErr, removeWindowsOwnerRecord(temporary))
	}
	from, fromErr := windows.UTF16PtrFromString(temporary)
	to, toErr := windows.UTF16PtrFromString(path)
	if fromErr != nil || toErr != nil {
		return errors.Join(fromErr, toErr, removeWindowsOwnerRecord(temporary))
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return errors.Join(err, removeWindowsOwnerRecord(temporary))
	}
	if err := verifyWindowsLockACL(path, ownerSID); err != nil {
		return errors.Join(err, removeWindowsOwnerRecord(path))
	}
	return nil
}

func removeWindowsOwnerRecord(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func validateWindowsDaemonOwnerRecord(record windowsDaemonOwnerRecord) error {
	if record.Schema != windowsDaemonOwnerSchema || record.PID == 0 || record.CreationTimeUnixNano <= 0 || !filepath.IsAbs(record.Executable) || filepath.Clean(record.Executable) != record.Executable || record.Executable != strings.ToLower(record.Executable) || len(record.ArgumentsSHA256) != sha256.Size*2 {
		return errUnsafeWindowsDaemonProcess
	}
	if _, err := hex.DecodeString(record.ArgumentsSHA256); err != nil {
		return errUnsafeWindowsDaemonProcess
	}
	return nil
}

func validWindowsExecutable(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
