package recipekey

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// After a rotate, the recipe's new key sealed to this machine replaces the old one in the key file, so
// a running machine keeps opening its vaults without pairing again (F26).
func TestRotatedReplacesTheRecipeKey(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	old, _ := recipe.NewToken("")
	f, err := New(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(config, f); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := Load(config)
	if err != nil || !ok || !bytes.Equal(loaded.Machine, f.Machine) {
		t.Fatalf("load %v %v", ok, err)
	}
	next, _ := recipe.NewToken(old.ID)
	public, _ := loaded.MachinePublic()
	sealed, err := recipe.SealRecipeKey(public, old.ID, next.PrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	got, changed, err := Rotated(config, loaded, sealed)
	if err != nil || !changed || !bytes.Equal(got.PrivateKey, next.PrivateKey()) {
		t.Fatalf("rotated %v %v", changed, err)
	}
	again, _, _ := Load(config)
	if !bytes.Equal(again.PrivateKey, next.PrivateKey()) {
		t.Fatal("the new key was not saved")
	}
	if _, changed, err := Rotated(config, again, sealed); err != nil || changed {
		t.Fatalf("a second delivery changed the file: %v %v", changed, err)
	}
	other, _ := New(old)
	if _, _, err := Rotated(config, other, sealed); err == nil {
		t.Fatal("another machine opened the sealed key")
	}
	if _, ok, err := Load(filepath.Join(t.TempDir(), "config.json")); ok || err != nil {
		t.Fatalf("no file: %v %v", ok, err)
	}
}

// A key file larger than 64 KiB, or an endless one, is refused after reading at most the limit.
func TestReadFileRefusesAnOversizeFile(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(Path(config), bytes.Repeat([]byte{' '}, maxFileSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(config); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("an oversize key file loaded: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if _, err := ReadFile("/dev/zero"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("/dev/zero read: %v", err)
	}
}
