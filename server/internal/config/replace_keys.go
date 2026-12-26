package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// replacedKeys are the state directory's keys an emergency run replaces (internal/breakglass), each file with what
// separates its keys. The first key is the one in use.
var replacedKeys = []struct{ file, separator string }{
	// The ring that opens stored secrets goes last: a crash in between leaves files that are done, and the next try does the rest.
	{"session_keys", "\n"}, {"mint_signing_keys", "\n"}, {"encryption_key", ","},
}

// ReplaceableKeys reports whether this server made its keys itself and so can make new ones.
func (c Config) ReplaceableKeys() bool { return c.replaceableKeys }

// AddKeys puts a new key before the old one in every file that has one key only. The server uses them from its next start.
func (c Config) AddKeys(now time.Time) error {
	return c.rewriteKeys(func(file string, keys []string) ([]string, error) {
		if len(keys) > 1 {
			return keys, nil
		}
		key, err := randomKey()
		if err != nil {
			return nil, err
		}
		if file == "mint_signing_keys" {
			key = "key-" + now.UTC().Format("20060102-150405") + ":" + key
		}
		return append([]string{key}, keys...), nil
	})
}

// ErrStateShared says that another server process runs with the same state directory, as during an update. It would not know new keys.
var ErrStateShared = errors.New("another server process uses the state directory")

// DropOldKeys leaves only the first key in every file, which has to be the one this process uses: nothing may be signed
// or sealed with another one anymore.
func (c Config) DropOldKeys() error {
	inUse := map[string]string{"session_keys": c.Secrets.SessionKeys[0], "mint_signing_keys": c.Secrets.MintSigningKeys[0], "encryption_key": splitCSV(c.Secrets.EncryptionKey)[0]}
	return c.rewriteKeys(func(file string, keys []string) ([]string, error) {
		if keys[0] != inUse[file] {
			return nil, fmt.Errorf("%s has a newer key than the one in use: restart the server first", file)
		}
		return keys[:1], nil
	})
}

func (c Config) rewriteKeys(change func(file string, keys []string) ([]string, error)) error {
	if !c.replaceableKeys {
		return errors.New("this server was given its keys and does not make them itself")
	}
	dir := filepath.Clean(c.StateDirectory)
	if err := checkStateDirectory(dir); err != nil {
		return err
	}
	return aloneWithState(c.stateHeld, func() error {
		// All are written aside before the first takes its place, so a full disk changes nothing.
		renames := []string{}
		defer func() {
			for _, tmp := range renames {
				os.Remove(tmp)
			}
		}()
		paths := []string{}
		for _, f := range replacedKeys {
			path := filepath.Join(dir, f.file)
			value, err := readStateFile(path)
			if err != nil {
				return err
			}
			keys := strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == ',' || r == ' ' || r == '\r' })
			if len(keys) == 0 {
				return fmt.Errorf("%s holds no key", path)
			}
			next, err := change(f.file, keys)
			if err != nil {
				return err
			}
			if len(next) == len(keys) {
				continue
			}
			tmp, err := writeAside(path, strings.Join(next, f.separator))
			if err != nil {
				return err
			}
			renames, paths = append(renames, tmp), append(paths, path)
		}
		for i, path := range paths {
			if err := os.Rename(renames[i], path); err != nil {
				return fmt.Errorf("replace %s: %w", path, err)
			}
		}
		return syncDir(dir)
	})
}

// writeAside writes value to a new file (0600) beside path, to be renamed into its place.
func writeAside(path, value string) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return "", fmt.Errorf("replace %s: %w", path, err)
	}
	_, err = tmp.WriteString(value + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", fmt.Errorf("replace %s: %w", path, errors.Join(err, os.Remove(tmp.Name())))
	}
	return tmp.Name(), nil
}
