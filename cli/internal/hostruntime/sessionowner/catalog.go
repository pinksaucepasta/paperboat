package sessionowner

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxCatalogEntries is the ceiling of Catalog.Maximum: the configured session
// limit's own ceiling (256) plus one active generation.
const MaxCatalogEntries = 257

// Catalog is the account's directory of sessions descriptors, one per version generation (each sessions child
// publishes its own). Maximum reuses the configured session limit plus one active generation.
type Catalog struct {
	Root, OwnerSID string
	Maximum        int
}

func Find(root, generation string) (string, error) {
	if !absolute(root) || !ValidGeneration(generation) {
		return "", ErrInvalid
	}
	return filepath.Join(root, generation+".json"), nil
}
func (c Catalog) validate() error {
	if !absolute(c.Root) || c.Maximum < 1 || c.Maximum > MaxCatalogEntries {
		return ErrInvalid
	}
	return nil
}
func (c Catalog) ReadAll(ctx context.Context, instance string) ([]Descriptor, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkCatalogRoot(c.Root, c.OwnerSID); err != nil {
		return nil, err
	}
	directory, err := os.Open(c.Root)
	if err != nil {
		return nil, err
	}
	entries, readErr := directory.ReadDir(c.Maximum + 17)
	closeErr := directory.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(entries) > c.Maximum+16 {
		return nil, ErrInvalid
	}
	result := make([]Descriptor, 0, c.Maximum)
	staging := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if catalogStagingName(entry.Name()) {
			if entry.IsDir() {
				return nil, ErrInvalid
			}
			staging++
			if staging > 16 {
				return nil, ErrInvalid
			}
			continue
		}
		generation := strings.TrimSuffix(entry.Name(), ".json")
		if entry.IsDir() || entry.Name() != generation+".json" || !ValidGeneration(generation) {
			return nil, ErrInvalid
		}
		d, err := Read(filepath.Join(c.Root, entry.Name()))
		if err != nil {
			return nil, err
		}
		if d.Generation != generation || d.Instance != instance {
			return nil, ErrInvalid
		}
		if len(result) >= c.Maximum {
			return nil, ErrInvalid
		}
		result = append(result, d)
	}
	return result, nil
}
func newCapability() ([]byte, error) {
	body := make([]byte, 32)
	_, err := rand.Read(body)
	if err != nil {
		return nil, err
	}
	return []byte(base64.RawURLEncoding.EncodeToString(body)), nil
}

func catalogFailure(err error) error { return errors.Join(ErrInvalid, err) }

func catalogStagingName(name string) bool {
	if strings.HasPrefix(name, ".paperboat-") {
		return ValidGeneration(strings.TrimPrefix(name, ".paperboat-"))
	}
	if len(name) <= 38 || name[0] != '.' || !ValidGeneration(name[1:33]) || name[33:38] != ".json" {
		return false
	}
	for _, c := range name[38:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
