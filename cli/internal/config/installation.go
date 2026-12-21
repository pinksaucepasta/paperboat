package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// InstallationID is the random id this install keeps in dir across sign-ins and sign-outs (made on first use).
// A login sends it, so the server replaces the install's older session instead of listing the device twice.
func InstallationID(dir string) (string, error) {
	path := filepath.Join(dir, "installation-id")
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); validInstallationID(id) {
			return id, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	if err := atomicWrite(path, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// validInstallationID matches the server's rule: 16 to 64 characters of [A-Za-z0-9_-].
func validInstallationID(id string) bool {
	return len(id) >= 16 && len(id) <= 64 && strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") == ""
}
