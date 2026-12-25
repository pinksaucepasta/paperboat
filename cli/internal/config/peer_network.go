package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// PeerNetworkState is one atomic secure-store record. Keys are independent of
// QUIC identity. Pending custody survives an interrupted registration;
// the signed configuration decides when it becomes the active key.
type PeerNetworkState struct {
	Version        int    `json:"version"`
	PrivateKey     []byte `json:"private_key,omitempty"`
	PendingKey     []byte `json:"pending_key,omitempty"`
	KeyGeneration  uint64 `json:"key_generation"`
	Generation     uint64 `json:"generation"`
	ConfigHash     string `json:"config_hash"`
	VirtualAddress string `json:"virtual_address"`
}

func (s PeerNetworkState) String() string { return "[peer network custody]" }

// UpdatePeerNetworkState serializes custody and configuration high-water updates
// across processes. A failed callback writes nothing. A failed durable write must
// prevent the caller from installing the corresponding network configuration.
func (s ProfileStore) UpdatePeerNetworkState(issuer, accountID, endpointID string, update func(*PeerNetworkState) error) (resultErr error) {
	if s.Path == "" || s.Secrets == nil || update == nil || !validCredentialID(accountID) || !validCredentialID(endpointID) {
		return ErrCredentialStoreUnavailable
	}
	issuer, err := NormalizeIssuer(issuer)
	if err != nil {
		return err
	}
	lock := newSharedLock(s.profilePath(issuer) + ".peer-network.lock")
	if err := lock.Lock(); err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, lock.Unlock()) }()
	digest := sha256.Sum256([]byte(issuer + "\x00" + accountID + "\x00" + endpointID))
	ref := "peer-network-v1-" + hex.EncodeToString(digest[:])
	previous, err := s.Secrets.Get(ref)
	if err != nil && !credentialAbsenceOnly(err) {
		return credentialStoreFailure("peer network custody could not be loaded", err)
	}
	state := PeerNetworkState{Version: 1}
	defer func() { clear(state.PrivateKey); clear(state.PendingKey) }()
	if err == nil {
		if len(previous) > 2048 {
			return errors.New("peer network custody is invalid; recover endpoint identity")
		}
		if err := json.Unmarshal([]byte(previous), &state); err != nil {
			return safeConfigCause("peer network custody is invalid; recover endpoint identity", err)
		}
		if !validPeerNetworkState(state) {
			return errors.New("peer network custody is invalid; recover endpoint identity")
		}
		canonical, err := json.Marshal(state)
		if err != nil {
			return safeConfigCause("peer network custody could not be validated", err)
		}
		if !bytes.Equal(canonical, []byte(previous)) {
			return errors.New("peer network custody is not canonical")
		}
	}
	oldGeneration, oldHash := state.Generation, state.ConfigHash
	if err := update(&state); err != nil {
		return err
	}
	if !validPeerNetworkState(state) || state.Generation < oldGeneration || state.Generation == oldGeneration && state.ConfigHash != oldHash {
		return errors.New("peer network custody update would roll back authority")
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	defer clear(encoded)
	if string(encoded) == previous {
		return nil
	}
	if err := s.Secrets.Set(ref, string(encoded)); err != nil {
		return credentialStoreFailure("peer network custody could not be stored", err)
	}
	return nil
}

func validPeerNetworkState(s PeerNetworkState) bool {
	if s.Version != 1 || len(s.PrivateKey) != 0 && len(s.PrivateKey) != 32 || len(s.PendingKey) != 0 && len(s.PendingKey) != 32 {
		return false
	}
	if (s.KeyGeneration == 0) != (len(s.PrivateKey) == 0) {
		return false
	}
	if s.Generation == 0 {
		return s.ConfigHash == ""
	}
	hash, err := hex.DecodeString(s.ConfigHash)
	return err == nil && len(hash) == 32 && hex.EncodeToString(hash) == s.ConfigHash && len(s.PrivateKey) == 32
}

// The last verified signed peer network configuration is kept in its own owner-only file beside the profile,
// so a daemon restarted while Paperboat is unreachable keeps its peers (F21-01). Integrity comes from custody:
// the reader installs it only if its body hash equals PeerNetworkState.ConfigHash.
func (s ProfileStore) peerNetworkConfigurationPath(issuer, accountID, endpointID string) (string, error) {
	if s.Path == "" || !validCredentialID(accountID) || !validCredentialID(endpointID) {
		return "", errors.New("peer network configuration path is invalid")
	}
	digest := sha256.Sum256([]byte(issuer + "\x00" + accountID + "\x00" + endpointID))
	return filepath.Join(s.Path, "peer-network-config-v1-"+hex.EncodeToString(digest[:])+".jwt"), nil
}

// SavePeerNetworkConfiguration replaces the persisted configuration with token, atomically, mode 0600.
func (s ProfileStore) SavePeerNetworkConfiguration(issuer, accountID, endpointID, token string) error {
	path, err := s.peerNetworkConfigurationPath(issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Path, 0o700); err != nil {
		return err
	}
	// A plain owner-only file, not a credential file: Windows credential files are DPAPI blobs of at most 5 KiB, which
	// the reader below does not unwrap and a real configuration exceeds. The document is signed and public; custody's
	// hash is its integrity.
	if token == "" { // cleared because Paperboat refused this endpoint: custody still matches the old copy, so it must not come back
		return atomicWrite(path, nil, 0o600)
	}
	return writePeerCopy(path, []byte(token))
}

// writePeerCopy replaces a copy of what the server sent without waiting for the disk: every change of a machine in the
// account sends a new one. It is flushed in the background, at once and then at most once per peerCopyFlushEvery, so an idle
// machine writes nothing and a power cut loses at most the last minute's change. Custody is flushed before the copy: one that
// a power cut lost or left old does not match the hash there (or the configuration, for relays) and is refused. The machine
// then has no peers until Paperboat answers, also not those on its own network.
func writePeerCopy(path string, data []byte) error {
	if err := atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true}); err != nil {
		return err
	}
	peerCopyFlushes.schedule(path)
	return nil
}

const peerCopyFlushEvery = time.Minute

var peerCopyFlushes = copyFlusher{every: peerCopyFlushEvery, flush: atomicfile.Flush, next: map[string]time.Time{}, waiting: map[string]bool{}}

// copyFlusher flushes changed files in the background, each at most once per every.
type copyFlusher struct {
	every   time.Duration
	flush   func(path string) error
	mu      sync.Mutex
	next    map[string]time.Time // when a file may be flushed again
	waiting map[string]bool      // files with a flush to come, which will cover this change too
}

func (f *copyFlusher) schedule(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.waiting[path] {
		return
	}
	f.waiting[path] = true
	time.AfterFunc(time.Until(f.next[path]), func() {
		defer safego.Report()
		f.mu.Lock()
		delete(f.waiting, path) // before the flush: a change during it gets its own
		f.next[path] = time.Now().Add(f.every)
		f.mu.Unlock()
		if err := f.flush(path); err != nil {
			diagnosticlog.TryWarn("peer network copy not flushed", "error", err)
		}
	})
}

// LoadPeerNetworkConfiguration reads the persisted configuration of at most limit bytes; "" when none.
func (s ProfileStore) LoadPeerNetworkConfiguration(issuer, accountID, endpointID string, limit int) (string, error) {
	path, err := s.peerNetworkConfigurationPath(issuer, accountID, endpointID)
	if err != nil {
		return "", err
	}
	data, err := readOwnerFile(path, limit)
	return string(data), err
}

// The trust behind this endpoint's verified certificate (the server's endpoint-certificate keys and the key ID that
// signed it) is kept the same way, so a daemon restarted while Paperboat is unreachable verifies its own certificate
// without asking (F21-01). Public keys only.
func (s ProfileStore) peerLocalTrustPath(issuer, accountID, endpointID string) (string, error) {
	return s.peerFilePath("peer-local-trust-v1-", issuer, accountID, endpointID)
}

// peerFilePath names an owner-only file beside the profile for one endpoint of one account.
func (s ProfileStore) peerFilePath(prefix, issuer, accountID, endpointID string) (string, error) {
	if s.Path == "" || !validCredentialID(accountID) || !validCredentialID(endpointID) {
		return "", errors.New("peer file path is invalid")
	}
	digest := sha256.Sum256([]byte(issuer + "\x00" + accountID + "\x00" + endpointID))
	return filepath.Join(s.Path, prefix+hex.EncodeToString(digest[:])+".json"), nil
}

// SavePeerNetworkRelays keeps the relay list and relay grants of the last answered renewal the same way, so a daemon restarted while
// Paperboat is unreachable can open relayed paths through its last known relays (each grant lasts at most
// relaylimits.MaxGrantLifetime and the relay enforces it). The reader verifies every claim against the restored
// configuration.
func (s ProfileStore) SavePeerNetworkRelays(issuer, accountID, endpointID string, data []byte) error {
	path, err := s.peerFilePath("peer-network-relays-v1-", issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Path, 0o700); err != nil {
		return err
	}
	return writePeerCopy(path, data)
}

// LoadPeerNetworkRelays reads the persisted relay state of at most limit bytes; nil when none.
func (s ProfileStore) LoadPeerNetworkRelays(issuer, accountID, endpointID string, limit int) ([]byte, error) {
	path, err := s.peerFilePath("peer-network-relays-v1-", issuer, accountID, endpointID)
	if err != nil {
		return nil, err
	}
	return readOwnerFile(path, limit)
}

// RemoveSupersededPeerNetworkFiles removes the configuration and relay files of every other endpoint, once both files
// of this one are written (an earlier enrollment's pair stayed beside the new one, 2026-12-08). Only for a store that
// holds a single endpoint, the host runtime's: the CLI's profile directory keeps one pair per account and session.
func (s ProfileStore) RemoveSupersededPeerNetworkFiles(issuer, accountID, endpointID string) error {
	configuration, err := s.peerNetworkConfigurationPath(issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	relays, err := s.peerFilePath("peer-network-relays-v1-", issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	for _, path := range []string{configuration, relays} {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(s.Path)
	if err != nil {
		return err
	}
	var failed error
	for _, entry := range entries {
		name := entry.Name()
		superseded := strings.HasPrefix(name, "peer-network-config-v1-") && strings.HasSuffix(name, ".jwt") && name != filepath.Base(configuration) ||
			strings.HasPrefix(name, "peer-network-relays-v1-") && strings.HasSuffix(name, ".json") && name != filepath.Base(relays)
		if !superseded {
			continue
		}
		if err := os.Remove(filepath.Join(s.Path, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// unflushedTrust holds the trust files whose last write failed. It may have failed after the rename, at the directory
// flush, so equal content does not prove the file is on the disk.
var unflushedTrust sync.Map

// SavePeerLocalTrust replaces the persisted local trust with data, atomically, mode 0600.
func (s ProfileStore) SavePeerLocalTrust(issuer, accountID, endpointID string, data []byte) error {
	path, err := s.peerLocalTrustPath(issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	// Every renewal confirms the trust, about once a minute; it rarely changes.
	if _, unflushed := unflushedTrust.Load(path); !unflushed {
		if held, err := readOwnerFile(path, len(data)); err == nil && held != nil && bytes.Equal(held, data) {
			return nil
		}
	}
	if err := os.MkdirAll(s.Path, 0o700); err != nil {
		return err
	}
	if err := atomicWrite(path, data, 0o600); err != nil {
		unflushedTrust.Store(path, true)
		return err
	}
	unflushedTrust.Delete(path)
	return nil
}

// LoadPeerLocalTrust reads the persisted local trust of at most limit bytes; nil when none.
func (s ProfileStore) LoadPeerLocalTrust(issuer, accountID, endpointID string, limit int) ([]byte, error) {
	path, err := s.peerLocalTrustPath(issuer, accountID, endpointID)
	if err != nil {
		return nil, err
	}
	return readOwnerFile(path, limit)
}

// DeletePeerLocalTrust removes the persisted local trust (Paperboat refused this endpoint); none is not an error.
func (s ProfileStore) DeletePeerLocalTrust(issuer, accountID, endpointID string) error {
	path, err := s.peerLocalTrustPath(issuer, accountID, endpointID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readOwnerFile reads at most limit bytes of path; nil when it does not exist.
func readOwnerFile(path string, limit int) ([]byte, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("persisted peer file " + filepath.Base(path) + " is too large")
	}
	return data, nil
}
