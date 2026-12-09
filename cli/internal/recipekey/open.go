package recipekey

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// BindingName is the root-only copy of the key file that the elevated recipe install writes into the
// installer state (P-06 B, K2). Only root code reads it; the user's recipe-key.json is never read by root.
const BindingName = "recipe-binding.json"

// Vault is one vault of a recipe answer: the vault key wrapped to the recipe key and the sealed values.
type Vault struct {
	Name     string
	KeyEpoch int
	Envelope []byte
	Wrapped  []byte
}

// Open unwraps every vault with the recipe key and returns the values whose name keep accepts (nil
// keeps all). A vault that does not open fails the whole read: the caller keeps what it had.
func Open(f File, vaults []Vault, keep func(name, value string) bool) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range vaults {
		vaultKey, err := recipe.UnwrapWithPrivate(f.PrivateKey, recipe.RecipeVaultInfo(v.Name, f.TokenID), v.Wrapped)
		if err != nil {
			return nil, fmt.Errorf("open vault %s with this machine's recipe key: %w", v.Name, err)
		}
		values, err := recipe.OpenValues(vaultKey, v.Name, v.KeyEpoch, v.Envelope)
		clear(vaultKey)
		if err != nil {
			return nil, fmt.Errorf("open the values of vault %s: %w", v.Name, err)
		}
		for name, value := range values {
			if keep == nil || keep(name, value) {
				out[name] = value
			}
		}
	}
	return out, nil
}

// Parse validates key file bytes.
func Parse(data []byte) (File, error) {
	var f File
	if err := json.Unmarshal(data, &f); err != nil || !recipe.ValidID(f.TokenID) || len(f.PrivateKey) != 32 || len(f.Machine) != 32 {
		return File{}, errors.New("the recipe key file is damaged; run the recipe install again")
	}
	return f, nil
}

// SaveFile writes f to path atomically, owner-only (0600; the owner is the writing process).
func SaveFile(path string, f File) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}); err != nil {
		return fmt.Errorf("save the recipe key: %w", err)
	}
	return nil
}

// RotatedKey opens the recipe's new key sealed to this machine after a rotate; changed is false when f
// already holds it. The caller saves the result where f came from.
func RotatedKey(f File, sealed []byte) (File, bool, error) {
	key, err := recipe.OpenRecipeKey(f.Machine, f.TokenID, sealed)
	if err != nil {
		return f, false, fmt.Errorf("open the recipe's new key sent after rotate: %w", err)
	}
	if bytes.Equal(key, f.PrivateKey) {
		return f, false, nil
	}
	f.PrivateKey = key
	return f, true, nil
}
