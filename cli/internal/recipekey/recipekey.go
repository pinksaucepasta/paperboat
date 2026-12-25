// Package recipekey is a recipe machine's key file (PLAN F26): the recipe's token id and
// private key (never the token's secret) and the machine's own private key, owner-only next to the
// pb config. pb pair writes it; pb env run and the daemon read it; a rotate replaces the recipe key.
package recipekey

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// File is the key file. Machine is the machine's own private key; rotate seals the recipe's new key
// to its public half. Both are hybridkem private keys; a file from before them has other names and is refused.
type File struct {
	TokenID    string `json:"token_id"`
	PrivateKey []byte `json:"recipe_private_key"`
	Machine    []byte `json:"machine_private_key"`
}

// Path is the key file of the pb config at configPath.
func Path(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "recipe-key.json")
}

// New is the key file for a token, with a fresh machine key.
func New(token recipe.Token) (File, error) {
	machine, err := hybridkem.NewPrivateKey()
	if err != nil {
		return File{}, err
	}
	return File{TokenID: token.ID, PrivateKey: token.PrivateKey(), Machine: machine}, nil
}

// MachinePublic is the public half of the machine key.
func (f File) MachinePublic() ([]byte, error) { return hybridkem.PublicKey(f.Machine) }

// Save writes the file atomically, owner-only.
func Save(configPath string, f File) error {
	path, err := filepath.Abs(Path(configPath))
	if err != nil {
		return err
	}
	return SaveFile(path, f)
}

// maxFileSize bounds reading a key file; a real one is a few hundred bytes.
const maxFileSize = 64 << 10

// ReadFile reads the key file at path and refuses one larger than 64 KiB.
func ReadFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileSize)
	}
	return data, nil
}

// Load reads the file; ok is false on a machine not paired from a recipe.
func Load(configPath string) (File, bool, error) {
	data, err := ReadFile(Path(configPath))
	if errors.Is(err, os.ErrNotExist) {
		return File{}, false, nil
	}
	if err != nil {
		return File{}, false, err
	}
	f, err := Parse(data)
	if err != nil {
		return File{}, false, err
	}
	return f, true, nil
}

// Rotated opens the recipe's new key sealed to this machine after a rotate and saves it; changed is
// false when the file already holds it.
func Rotated(configPath string, f File, sealed []byte) (File, bool, error) {
	f, changed, err := RotatedKey(f, sealed)
	if err != nil || !changed {
		return f, false, err
	}
	return f, true, Save(configPath, f)
}
