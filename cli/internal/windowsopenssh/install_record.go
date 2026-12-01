package windowsopenssh

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// InstallRecordName is the record pairing writes when it installed Microsoft OpenSSH on a machine that had none
// (C:\ProgramData\Paperboat\openssh-install.json). pb uninstall keeps OpenSSH, since other programs may use it by then,
// and reads this record to say so; nothing else depends on it.
const InstallRecordName = "openssh-install.json"

// InstallRecord says Paperboat installed OpenSSH: the approved version and where it went.
type InstallRecord struct {
	Schema      int       `json:"schema"`
	Version     string    `json:"version"`
	InstallRoot string    `json:"install_root"`
	InstalledAt time.Time `json:"installed_at"`
}

// installRecordMaxBytes bounds the read: the record is a few hundred bytes.
const installRecordMaxBytes = 4096

// ReadInstallRecord returns the record at path, or false when there is none or it is not a valid record.
func ReadInstallRecord(path string) (InstallRecord, bool) {
	if path == "" || !filepath.IsAbs(path) {
		return InstallRecord{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return InstallRecord{}, false
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, installRecordMaxBytes+1))
	if err != nil || len(body) > installRecordMaxBytes {
		return InstallRecord{}, false
	}
	var record InstallRecord
	if json.Unmarshal(body, &record) != nil || record.Schema != 1 || record.InstallRoot == "" || !filepath.IsAbs(record.InstallRoot) {
		return InstallRecord{}, false
	}
	return record, true
}

func encodeInstallRecord(record InstallRecord) ([]byte, error) {
	if record.Schema != 1 || !filepath.IsAbs(record.InstallRoot) {
		return nil, errors.New("invalid OpenSSH install record")
	}
	return json.Marshal(record)
}
