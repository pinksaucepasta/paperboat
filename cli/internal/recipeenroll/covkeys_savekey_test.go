package recipeenroll

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// SaveKey must refuse an unreadable machine key without writing anything, so a failed pairing leaves
// the previously saved recipe key untouched for Undo, and must save a good key and return its public half.
func TestCovKeysSaveKeyRefusesBadMachineKeyWithoutWritingAndSavesGoodKey(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, err := recipe.NewToken("")
	if err != nil {
		t.Fatal(err)
	}
	base, err := recipekey.New(token)
	if err != nil {
		t.Fatal(err)
	}
	covKeysMachine := func(fill byte) []byte {
		machine := make([]byte, 32)
		for i := range machine {
			machine[i] = fill + byte(i)
		}
		return machine
	}
	keyPath := recipekey.Path(cfg.Path())

	bad := base
	bad.Machine = []byte{1, 2, 3}
	public, err := SaveKey(cfg, bad)
	if err == nil || !strings.Contains(err.Error(), "read the recipe machine key") {
		t.Fatalf("short machine key: public=%v err=%v", public, err)
	}
	if len(public) != 0 {
		t.Fatalf("short machine key returned public half %v", public)
	}
	if _, statErr := os.Stat(keyPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("short machine key wrote %s: %v", keyPath, statErr)
	}

	good := base
	good.Machine = covKeysMachine(0x11)
	wantPublic, err := good.MachinePublic()
	if err != nil {
		t.Fatal(err)
	}
	public, err = SaveKey(cfg, good)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(public, wantPublic) || len(public) != hybridkem.PublicKeySize {
		t.Fatalf("saved key public half = %v, want %v", public, wantPublic)
	}
	loaded, ok, err := recipekey.Load(cfg.Path())
	if err != nil || !ok || loaded.TokenID != good.TokenID || !bytes.Equal(loaded.Machine, good.Machine) || !bytes.Equal(loaded.PrivateKey, good.PrivateKey) {
		t.Fatalf("loaded saved key ok=%v err=%v token=%q machine=%v private=%v", ok, err, loaded.TokenID, loaded.Machine, loaded.PrivateKey)
	}

	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, machine := range [][]byte{{1, 2, 3}, nil} {
		bad.Machine = machine
		badPublic, badErr := SaveKey(cfg, bad)
		if badErr == nil || !strings.Contains(badErr.Error(), "read the recipe machine key") || len(badPublic) != 0 {
			t.Fatalf("bad machine key %v: public=%v err=%v", machine, badPublic, badErr)
		}
		after, readErr := os.ReadFile(keyPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("bad machine key clobbered the previously saved recipe key")
		}
	}
	loaded, ok, err = recipekey.Load(cfg.Path())
	if err != nil || !ok || !bytes.Equal(loaded.Machine, good.Machine) {
		t.Fatalf("previous key after bad saves ok=%v err=%v machine=%v", ok, err, loaded.Machine)
	}
}
