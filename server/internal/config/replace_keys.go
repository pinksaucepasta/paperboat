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

// DropOldKeys leaves only the first key in every file. Nothing may be signed or sealed with another one anymore.
func (c Config) DropOldKeys() error {
	return c.rewriteKeys(func(_ string, keys []string) ([]string, error) { return keys[:1], nil })
}

func (c Config) rewriteKeys(change func(file string, keys []string) ([]string, error)) error {
	if !c.replaceableKeys {
		return errors.New("this server was given its keys and does not make them itself")
	}
	dir := filepath.Clean(c.StateDirectory)
	if err := checkStateDirectory(dir); err != nil {
		return err
	}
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
		if err := replaceStateFile(path, strings.Join(next, f.separator)); err != nil {
			return err
		}
	}
	return nil
}

// replaceStateFile writes value beside path and renames it into place: a crash leaves the old file or the new one.
func replaceStateFile(path, value string) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*") // 0600
	if err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(value + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
