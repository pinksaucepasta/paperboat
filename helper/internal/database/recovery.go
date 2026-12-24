// Package database is the PostgreSQL of a self-hosted Paperboat on this machine: installing it, backing it up with pgBackRest
// (backup.sh, the same script our own cloud uses) and bringing it back on an empty machine.
package database

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// RecoveryKey opens the backups and the keys and settings inside them. It is shown once and never stored: the machine keeps only
// what it needs to make backups (MachineKeys), from which the recovery key cannot be computed.
type RecoveryKey struct{ seed [32]byte }

const (
	recoveryKeyPrefix = "pbrk-"
	recoveryKeyGroup  = 8
	bundleInfo        = "paperboat installation keys and settings v1"
	// MaxBundleBytes bounds the keys and settings of one installation, unpacked. The database has the same limit for the sealed form.
	MaxBundleBytes = 4 << 20
)

var (
	ErrRecoveryKey = errors.New("this is not a recovery key: it starts with pbrk- and has 64 letters and digits")
	ErrWrongKey    = errors.New("this recovery key does not belong to this backup")

	base32Text = base32.StdEncoding.WithPadding(base32.NoPadding)
)

// NewRecoveryKey makes the key of a new installation.
func NewRecoveryKey() (RecoveryKey, error) {
	var k RecoveryKey
	_, err := rand.Read(k.seed[:])
	return k, err
}

// ParseRecoveryKey reads what a person typed: capitals, spaces and dashes do not matter. A typing mistake is found here, by the
// checksum, not later as a backup that does not open.
func ParseRecoveryKey(text string) (RecoveryKey, error) {
	text = strings.ToUpper(strings.Map(func(r rune) rune {
		if strings.ContainsRune(" -\t\r\n", r) {
			return -1
		}
		return r
	}, text))
	var k RecoveryKey
	body, ok := strings.CutPrefix(text, "PBRK")
	raw, err := base32Text.DecodeString(body)
	// 40 bytes are exactly 64 characters, so every text has one meaning.
	if !ok || err != nil || len(raw) != 40 || !bytes.Equal(raw[32:], recoveryChecksum(raw[:32])) {
		return k, ErrRecoveryKey
	}
	copy(k.seed[:], raw)
	return k, nil
}

func recoveryChecksum(seed []byte) []byte {
	sum := sha256.Sum256(append([]byte("paperboat recovery key v1\x00"), seed...))
	return sum[:8]
}

// Text is the key as it is shown, in groups that are easy to copy by hand.
func (k RecoveryKey) Text() string {
	body := strings.ToLower(base32Text.EncodeToString(append(k.seed[:], recoveryChecksum(k.seed[:])...)))
	var groups []string
	for ; body != ""; body = body[recoveryKeyGroup:] {
		groups = append(groups, body[:recoveryKeyGroup])
	}
	return recoveryKeyPrefix + strings.Join(groups, "-")
}

// String keeps the key out of logs and error messages.
func (k RecoveryKey) String() string   { return "(recovery key)" }
func (k RecoveryKey) GoString() string { return k.String() }

// MachineKeys is what stays on the machine, for root only: the passphrase pgBackRest encrypts with, the public half that locks the
// keys and settings, and the key that proves they come from this machine. Together they do not give the recovery key.
type MachineKeys struct {
	BackupPassphrase string `json:"backup_passphrase"`
	LockPublic       []byte `json:"lock_public"`
	// Origin keeps a forged bundle out: anyone who can write to the database could seal one with a public key alone, and a restore
	// writes its files as root.
	Origin []byte `json:"origin"`
}

func (k RecoveryKey) derive(purpose string) ([]byte, error) {
	return hkdf.Key(sha256.New, k.seed[:], nil, "paperboat recovery "+purpose+" v1", 32)
}

func (k RecoveryKey) lock() (hpke.PrivateKey, error) {
	raw, err := k.derive("lock")
	if err != nil {
		return nil, err
	}
	return hpke.DHKEM(ecdh.X25519()).NewPrivateKey(raw)
}

// MachineKeys computes what the machine keeps.
func (k RecoveryKey) MachineKeys() (MachineKeys, error) {
	pass, err := k.derive("backup passphrase")
	if err != nil {
		return MachineKeys{}, err
	}
	private, err := k.lock()
	if err != nil {
		return MachineKeys{}, err
	}
	origin, err := k.derive("origin")
	if err != nil {
		return MachineKeys{}, err
	}
	return MachineKeys{BackupPassphrase: hex.EncodeToString(pass), LockPublic: private.PublicKey().Bytes(), Origin: origin}, nil
}

func originTag(key, sealed []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(sealed)
	return mac.Sum(nil)
}

// Bundle is what a restore needs beside the database: the settings file and the secrets of the installation.
type Bundle struct {
	// Release is the version that wrote it. A restore installs exactly this one.
	Release string `json:"release"`
	// Files are contents by absolute path. All of them are owner-only.
	Files map[string][]byte `json:"files"`
}

func (b Bundle) validate() error {
	if b.Release == "" || len(b.Files) == 0 {
		return errors.New("the keys and settings of the installation are incomplete")
	}
	for path := range b.Files {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return fmt.Errorf("the keys and settings name an invalid file %q", path)
		}
	}
	return nil
}

// Lock seals b so that only the recovery key opens it.
func (m MachineKeys) Lock(b Bundle) ([]byte, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	public, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(m.LockPublic)
	if err != nil {
		return nil, fmt.Errorf("lock the keys and settings: %w", err)
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	if len(plain) > MaxBundleBytes {
		return nil, fmt.Errorf("the keys and settings of the installation are larger than %d MiB", MaxBundleBytes>>20)
	}
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	if _, err = w.Write(plain); err == nil {
		err = w.Close()
	}
	if err != nil {
		return nil, err
	}
	if len(m.Origin) != sha256.Size {
		return nil, errors.New("the machine's backup keys are damaged")
	}
	sealed, err := hpke.Seal(public, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(bundleInfo), packed.Bytes())
	if err != nil {
		return nil, fmt.Errorf("lock the keys and settings: %w", err)
	}
	return append(originTag(m.Origin, sealed), sealed...), nil
}

// Open reads what Lock sealed; ErrWrongKey when it was sealed for another key, by someone else, or was changed.
func (k RecoveryKey) Open(locked []byte) (Bundle, error) {
	origin, err := k.derive("origin")
	if err != nil {
		return Bundle{}, err
	}
	if len(locked) < sha256.Size || !hmac.Equal(locked[:sha256.Size], originTag(origin, locked[sha256.Size:])) {
		return Bundle{}, ErrWrongKey
	}
	sealed := locked[sha256.Size:]
	private, err := k.lock()
	if err != nil {
		return Bundle{}, err
	}
	packed, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(bundleInfo), sealed)
	if err != nil {
		return Bundle{}, ErrWrongKey
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return Bundle{}, fmt.Errorf("unpack the keys and settings: %w", err)
	}
	plain, err := io.ReadAll(io.LimitReader(r, MaxBundleBytes+1))
	if err != nil {
		return Bundle{}, fmt.Errorf("unpack the keys and settings: %w", err)
	}
	var b Bundle
	if len(plain) > MaxBundleBytes {
		return Bundle{}, errors.New("the keys and settings in the backup are too large")
	}
	if err := json.Unmarshal(plain, &b); err != nil {
		return Bundle{}, fmt.Errorf("read the keys and settings: %w", err)
	}
	return b, b.validate()
}

// Write puts the files of b back, owner-only, all below one of roots. A file that is there with other content is never replaced:
// it may be the only copy of a key.
func (b Bundle) Write(roots ...string) error {
	if err := b.validate(); err != nil {
		return err
	}
	for path, content := range b.Files {
		if !slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/") }) {
			return fmt.Errorf("the backup holds a file outside the installation: %q", path)
		}
		if now, err := os.ReadFile(path); err == nil && !bytes.Equal(now, content) {
			return fmt.Errorf("%s is there already with other content; move it away and restore again", path)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	var written []string
	for path, content := range b.Files {
		if err := containers.WritePrivateFile(path, content); err != nil {
			return errors.Join(fmt.Errorf("write %s: %w", path, err), removeFiles(written...))
		}
		written = append(written, path)
	}
	return nil
}
