package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

type Registration struct {
	Version                int       `json:"version"`
	ServerURL              string    `json:"server_url"`
	AccountID              string    `json:"account_id,omitempty"`
	MachineID              string    `json:"machine_id"`
	EnvironmentID          string    `json:"environment_id"`
	PublicKeyID            string    `json:"public_key_id"`
	PublicIdentityKey      string    `json:"public_identity_key"`
	InboxPath              string    `json:"inbox_path"`
	InstallationGeneration int64     `json:"installation_generation"`
	SSHUser                string    `json:"ssh_user,omitempty"`
	SSHPort                uint16    `json:"ssh_port,omitempty"`
	UpdatedAt              time.Time `json:"updated_at"`
}

func (s *Store) SaveRegistration(value Registration) error {

	if strings.TrimSpace(value.ServerURL) == "" || strings.TrimSpace(value.MachineID) == "" ||
		strings.TrimSpace(value.EnvironmentID) == "" || value.PublicKeyID != s.key.ID ||
		strings.TrimSpace(value.PublicIdentityKey) == "" || !filepath.IsAbs(value.InboxPath) || value.InstallationGeneration < 1 ||
		value.UpdatedAt.IsZero() || value.SSHPort == 0 != (strings.TrimSpace(value.SSHUser) == "") {
		return ErrInvalidStore
	}
	value.Version = 1
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	path := filepath.Join(s.config.StateRoot, "machine-registration.json")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return ErrInvalidStore
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicfile.Write(path, encoded, atomicfile.CurrentOwnerOptions(0o600))
}

// RegisteredServer is the server the enrollment in stateRoot names, "" when there is none. Unlike Open it writes nothing.
func RegisteredServer(stateRoot string) (string, error) {
	file, err := os.Open(filepath.Join(stateRoot, "machine-registration.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	var value Registration
	if err := json.NewDecoder(io.LimitReader(file, 8192)).Decode(&value); err != nil {
		return "", err
	}
	return value.ServerURL, nil
}

func (s *Store) Registration() (Registration, error) {
	path := filepath.Join(s.config.StateRoot, "machine-registration.json")
	info, err := os.Lstat(path)
	if err != nil {
		return Registration{}, err
	}
	if !secureIdentityPath(path, info, true) {
		return Registration{}, ErrInvalidStore
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return Registration{}, invalidIdentityStore(err)
	}
	if len(encoded) > 8192 {
		return Registration{}, ErrInvalidStore
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	// A file this or another release wrote: fields it does not know are ignored, so an update or a rollback still loads it.
	var value Registration
	if err := decoder.Decode(&value); err != nil {
		return Registration{}, invalidIdentityStore(err)
	}
	var extra any
	trailingErr := decoder.Decode(&extra)
	if trailingErr != nil && trailingErr != io.EOF {
		return Registration{}, invalidIdentityStore(trailingErr)
	}
	if trailingErr != io.EOF || value.Version != 1 ||
		value.PublicKeyID != s.key.ID || strings.TrimSpace(value.MachineID) == "" ||
		strings.TrimSpace(value.ServerURL) == "" || !filepath.IsAbs(value.InboxPath) || value.InstallationGeneration < 1 {
		return Registration{}, ErrInvalidStore
	}

	if value.SSHPort == 0 != (strings.TrimSpace(value.SSHUser) == "") {
		return Registration{}, ErrInvalidStore
	}
	return value, nil
}
