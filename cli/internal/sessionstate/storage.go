package sessionstate

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/boundedread"
)

const MaxSessionBytes = 2 << 20

var ErrDirectoryBusy = errors.New("SDK state directory is already in use; choose another directory or close its client")

type Memory struct {
	mu    sync.Mutex
	value Session
}

func (s *Memory) Load() (Session, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.value, nil }
func (s *Memory) Save(v Session) error   { s.mu.Lock(); defer s.mu.Unlock(); s.value = v; return nil }
func (s *Memory) Clear() error           { return s.Save(Session{}) }

// Directory exclusively owns one explicit SDK directory; it never discovers user-profile state.
type Directory struct {
	path     string
	unlock   func() error
	once     sync.Once
	closeErr error
}

func OpenDirectory(path string) (*Directory, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("SDK state path must be a real directory")
	}
	if err = securePath(path, true); err != nil {
		return nil, err
	}
	unlock, err := lockDirectory(filepath.Join(path, ".sdk.lock"))
	if err != nil {
		return nil, err
	}
	return &Directory{path: path, unlock: unlock}, nil
}

func (s *Directory) Load() (Session, error) {
	path := filepath.Join(s.path, "sdk-session.json")
	file, err := openPrivate(path)
	if errors.Is(err, os.ErrNotExist) {
		return Session{}, nil
	}
	if err != nil {
		return Session{}, err
	}
	defer file.Close()
	if err = validatePrivate(file); err != nil {
		return Session{}, err
	}
	raw, err := boundedread.All(file, MaxSessionBytes)
	if errors.Is(err, boundedread.ErrTooLarge) {
		return Session{}, errors.New("SDK session state exceeds its size limit")
	}
	if err != nil {
		return Session{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// A file this or another release wrote: fields it does not know are ignored, so an update or a rollback still loads it.
	var value Session
	if err = decoder.Decode(&value); err != nil {
		return Session{}, errors.New("SDK session state is invalid")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Session{}, errors.New("SDK session state contains trailing data")
	}
	if value.ID == "" || value.Issuer == "" || value.AccessToken == "" || value.RefreshToken == "" || !strings.EqualFold(value.TokenType, "Bearer") || value.ExpiresAt.IsZero() {
		return Session{}, errors.New("SDK session state is incomplete; choose another StateDir")
	}
	if value.RefreshAttempt != "" {
		decoded, err := hex.DecodeString(value.RefreshAttempt)
		if err != nil || len(decoded) != 32 || strings.ToLower(value.RefreshAttempt) != value.RefreshAttempt {
			return Session{}, errors.New("SDK refresh attempt state is invalid")
		}
	}
	return value, nil
}

func (s *Directory) Save(v Session) (resultErr error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw) > MaxSessionBytes {
		return errors.New("SDK session state exceeds its size limit")
	}
	//paperboat:allow-source-policy atomic-replacement owner=sessionstate reason=synced-private-temp-same-directory
	file, err := os.CreateTemp(s.path, ".sdk-session-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() {
		_ = file.Close()
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	if err = securePath(name, false); err != nil {
		return err
	}
	if _, err = file.Write(raw); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return replaceState(name, filepath.Join(s.path, "sdk-session.json"))
}
func (s *Directory) Clear() error { return removeState(filepath.Join(s.path, "sdk-session.json")) }
func (s *Directory) Close() error { s.once.Do(func() { s.closeErr = s.unlock() }); return s.closeErr }
