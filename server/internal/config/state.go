package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxStateFileBytes bounds one generated secret file (a key ring of a few keys).
const maxStateFileBytes = 64 << 10

// generatedSecret is one key the server can make itself.
type generatedSecret struct {
	file   string
	unset  bool // neither the environment, a secret file nor the config file gave it
	create func() (string, error)
	assign func(string)
}

// loadGeneratedSecrets fills every key the server can make itself from the state directory, creating each file once
// (0600) and reusing it on every later start, as relay/selfhost/state.go Initialize does for a node's identity. A
// value given in the environment (or its _FILE) wins. Rotation is unchanged: a ring file (session_keys,
// encryption_key) takes the new key first and keeps the old one; mint_signing_keys takes a second kid:key line and
// PAPERBOAT_MINT_ACTIVE_KEY_ID names the active one. Every server instance sharing a database must share this
// directory or be given the keys.
func (c *Config) loadGeneratedSecrets() error {
	dir := filepath.Clean(c.StateDirectory) // a trailing slash would make lstat follow a symlink
	// Instances sharing a database must share keys; a per-host state directory would give each its own.
	if c.StateDirectory == "" || c.ServerInstances > 1 {
		return nil
	}
	if !filepath.IsAbs(dir) {
		return errors.New("state_directory (PAPERBOAT_STATE_DIRECTORY) must be an absolute path")
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create the state directory: %w", err)
		}
	}
	if err := checkStateDirectory(dir); err != nil {
		return err
	}
	def := Default()
	for _, s := range []generatedSecret{
		{"session_keys", slices.Equal(c.Secrets.SessionKeys, def.Secrets.SessionKeys), randomKey,
			func(v string) { c.Secrets.SessionKeys = splitCSV(strings.ReplaceAll(v, "\n", ",")) }},
		{"encryption_key", c.Secrets.EncryptionKey == def.Secrets.EncryptionKey, randomKey,
			func(v string) { c.Secrets.EncryptionKey = v }},
		{"mint_signing_keys", len(c.Secrets.MintSigningKeys) == 0,
			func() (string, error) {
				if strings.TrimSpace(c.CLIAuth.MintActiveKeyID) == "" {
					return "", errors.New("mint_active_key_id (PAPERBOAT_MINT_ACTIVE_KEY_ID) must not be empty")
				}
				k, err := randomKey()
				return c.CLIAuth.MintActiveKeyID + ":" + k, err
			},
			func(v string) { c.Secrets.MintSigningKeys = splitCSV(strings.ReplaceAll(v, "\n", ",")) }},
		{"edge_control_credential", c.Secrets.EdgeControlCredential == "", randomKey,
			func(v string) { c.Secrets.EdgeControlCredential = v }},
	} {
		if !s.unset {
			continue
		}
		v, err := readOrCreateStateFile(filepath.Join(dir, s.file), s.create)
		if err != nil {
			return err
		}
		s.assign(v)
	}
	// A key another process just linked may not be durable yet; sealed data must never depend on a lost entry.
	return syncDir(dir)
}

// randomKey is 32 random bytes, base64url: a session or encryption key, an edge credential, or an Ed25519 seed.
func randomKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate a key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// readOrCreateStateFile returns the file's value, creating it with create() first if it does not exist. The new file
// is written aside and linked into place, so two processes starting together (migrate and serve) both end up with
// the one that won.
func readOrCreateStateFile(path string, create func() (string, error)) (string, error) {
	if v, err := readStateFile(path); !errors.Is(err, os.ErrNotExist) {
		return v, err
	}
	value, err := create()
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*") // 0600
	if err != nil {
		return "", fmt.Errorf("create %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(value + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		if err = os.Link(tmp.Name(), path); errors.Is(err, os.ErrExist) {
			err = nil
		} else if err == nil {
			err = syncDir(filepath.Dir(path)) // a lost link would regenerate a key that sealed data already depends on
		}
	}
	if err != nil {
		return "", fmt.Errorf("create %s: %w", path, err)
	}
	return readStateFile(path)
}

// checkStateDirectory refuses a directory another user could swap files in: a symlink, one that is not ours (or
// root's), or one writable by group or others.
func checkStateDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("check the state directory: %w", err)
	}
	if !info.IsDir() || !ownedByUs(info) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("state directory %s must be a real directory owned by the server's user and not writable by others (chmod 700)", dir)
	}
	return nil
}

func readStateFile(path string) (string, error) {
	f, err := openNoFollow(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return "", fmt.Errorf("open %s: %w (symlinks and special files are refused)", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || !ownedByUs(info) {
		return "", fmt.Errorf("%s must be a regular file owned by the server's user that only its owner can read (chmod 600)", path)
	}
	if info.Size() > maxStateFileBytes {
		return "", fmt.Errorf("%s is larger than %d bytes", path, maxStateFileBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStateFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > maxStateFileBytes { // grew after the stat
		return "", fmt.Errorf("%s is larger than %d bytes", path, maxStateFileBytes)
	}
	value := strings.TrimSpace(string(b))
	if value == "" {
		return "", fmt.Errorf("%s is empty: restore it from a backup", path)
	}
	return value, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}
