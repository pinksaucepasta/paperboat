package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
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
// (0600) and reusing it on every later start, as helper/internal/selfhost/state.go Initialize does for a node's identity. A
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
	err := checkStateDirectory(dir)
	if err != nil {
		return err
	}
	if c.stateHeld, err = holdState(dir); err != nil {
		return fmt.Errorf("hold the state directory: %w", err)
	}
	def := Default()
	keyNamed := c.CLIAuth.MintActiveKeyID != def.CLIAuth.MintActiveKeyID // then which key signs is not ours to change
	cert := &c.Certificates
	made := map[string]bool{}
	if err := checkMasterKeySwitch(dir, *cert); err != nil {
		return err
	}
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
			func(v string) {
				c.Secrets.MintSigningKeys = splitCSV(strings.ReplaceAll(v, "\n", ","))
				if !keyNamed { // the first one signs
					c.CLIAuth.MintActiveKeyID, _, _ = strings.Cut(c.Secrets.MintSigningKeys[0], ":")
				}
			}},
		{"edge_control_credential", c.Secrets.EdgeControlCredential == "", randomKey,
			func(v string) { c.Secrets.EdgeControlCredential = v }},
		{"acme_account_key", cert.Enabled && cert.AccountKeyReference == "", acmeAccountKey,
			func(v string) { cert.AccountKeyReference = c.certificateReference("state:acme_account_key", v) }},
		{"certificate_master_key", cert.Enabled && cert.MasterKeyReference == "", randomKey,
			func(v string) { cert.MasterKeyReference = c.certificateReference(generatedMasterKey, v) }},
		{"certificate_owner_id", cert.Enabled && cert.OwnerID == "", randomKey,
			func(v string) { cert.OwnerID = v }},
	} {
		if !s.unset {
			continue
		}
		v, err := readOrCreateStateFile(filepath.Join(dir, s.file), s.create)
		if err != nil {
			return err
		}
		s.assign(v)
		made[s.file] = true
	}
	c.replaceableKeys = made["session_keys"] && made["encryption_key"] && made["mint_signing_keys"] && !keyNamed
	// A key another process just linked may not be durable yet; sealed data must never depend on a lost entry.
	return syncDir(dir)
}

// generatedMasterKey is the state-directory master key's reference; certificates sealed with it record this name.
const generatedMasterKey = "state:certificate_master_key"

// checkMasterKeySwitch refuses an explicit master key reference once the state directory holds a generated master
// key: certificates already stored were sealed with the generated key and would become unreadable.
func checkMasterKeySwitch(dir string, cert Certificates) error {
	if !cert.Enabled || cert.MasterKeyReference == "" || cert.MasterKeyReference == generatedMasterKey {
		return nil
	}
	path := filepath.Join(dir, "certificate_master_key")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	return fmt.Errorf("PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE names %q, but %s holds the generated master key "+
		"that sealed the stored certificates, which would become unreadable: unset PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE "+
		"to keep the generated key, or remove %s only after deleting every stored certificate", cert.MasterKeyReference, path, path)
}

// deriveCertificates fills what an operator need not give for managed certificates: Let’s Encrypt production,
// Cloudflare as the DNS company, a public CAA resolver, and the edge control credential as the distribution credential.
// A value set in the environment or the config file wins.
func (c *Config) deriveCertificates() {
	cert := &c.Certificates
	if !cert.Enabled {
		return
	}
	for _, d := range []struct {
		target *string
		value  string
	}{
		{&cert.DirectoryURL, "https://acme-v02.api.letsencrypt.org/directory"},
		{&cert.Issuer, "letsencrypt"},
		{&cert.DNSProvider, "cloudflare"},
		{&cert.CAAResolver, "1.1.1.1:53"},
	} {
		if strings.TrimSpace(*d.target) == "" {
			*d.target = d.value
		}
	}
	if cert.DistributionCredentialReference == "" && c.Secrets.EdgeControlCredential != "" {
		cert.DistributionCredentialReference = c.certificateReference("state:edge_control_credential", c.Secrets.EdgeControlCredential)
	}
}

// certificateReference records value under reference for the certificate runtime and returns the reference.
func (c *Config) certificateReference(reference, value string) string {
	if c.Secrets.CertificateReferences == nil {
		c.Secrets.CertificateReferences = map[string]string{}
	}
	c.Secrets.CertificateReferences[reference] = value
	return reference
}

// acmeAccountKey is a new ACME account key: ECDSA P-256, PKCS#8 PEM (certmagic's default key type).
func acmeAccountKey() (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", fmt.Errorf("generate the ACME account key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("encode the ACME account key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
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
