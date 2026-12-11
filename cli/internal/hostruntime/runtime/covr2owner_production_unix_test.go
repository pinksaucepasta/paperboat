//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// covR2OwnerProductionEnv builds a valid NewProductionOwner environment: a canonical
// workspace, an absolute temp state root, and the default shell. Callers mutate one
// entry per refusal case.
func covR2OwnerProductionEnv(t *testing.T) (map[string]string, string, string) {
	t.Helper()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(t.TempDir(), "state")
	env := map[string]string{
		"PAPERBOAT_RUNTIME_STATE_ROOT": stateRoot,
		"PAPERBOAT_WORKSPACE_ROOT":     workspace,
		"PAPERBOAT_SHELL":              "/bin/sh",
	}
	return env, stateRoot, workspace
}

func covR2OwnerPlantAgentToken(t *testing.T, stateRoot string, contents []byte) string {
	t.Helper()
	tokenPath := filepath.Join(stateRoot, "agent", "token")
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokenPath, 0o600); err != nil {
		t.Fatal(err)
	}
	return tokenPath
}

func covR2OwnerAssertNoStore(t *testing.T, stateRoot string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(stateRoot, "state.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state store was opened before the refusal (stat err=%v)", err)
	}
}

func covR2OwnerAssertTokenUnchanged(t *testing.T, tokenPath string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("agent token bytes = %q, want unchanged %q", got, want)
	}
}

// NewProductionOwner must refuse a non-canonical workspace, a relative shell, a
// short persisted agent token, and a non-loopback listen address — each before
// creating any token or opening the durable store, so a refused hostd start
// leaves the machine's state untouched.
func TestCovR2OwnerNewProductionOwnerRefusesBadWorkspaceShellTokenAndListen(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as the login user, as paperboatd runs hostd (config.FromEnv ignores PAPERBOAT_RUNTIME_STATE_ROOT for root)")
	}
	environ := func(env map[string]string) func(string) string {
		return func(name string) string { return env[name] }
	}

	t.Run("non-canonical workspace", func(t *testing.T) {
		env, stateRoot, workspace := covR2OwnerProductionEnv(t)
		env["PAPERBOAT_WORKSPACE_ROOT"] = workspace + string(os.PathSeparator) + "."
		owner, err := NewProductionOwner(context.Background(), "test", environ(env))
		if owner != nil || !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("owner=%v err=%v, want nil + ErrProductionInvalid", owner, err)
		}
		if _, statErr := os.Lstat(filepath.Join(stateRoot, "agent", "token")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("agent token was created before workspace validation (stat err=%v)", statErr)
		}
		covR2OwnerAssertNoStore(t, stateRoot)
	})

	t.Run("relative shell", func(t *testing.T) {
		env, stateRoot, _ := covR2OwnerProductionEnv(t)
		env["PAPERBOAT_SHELL"] = "relative"
		owner, err := NewProductionOwner(context.Background(), "test", environ(env))
		if owner != nil || !errors.Is(err, ErrProductionInvalid) {
			t.Fatalf("owner=%v err=%v, want nil + ErrProductionInvalid", owner, err)
		}
		if _, statErr := os.Lstat(filepath.Join(stateRoot, "agent", "token")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("agent token was created before shell validation (stat err=%v)", statErr)
		}
		covR2OwnerAssertNoStore(t, stateRoot)
	})

	t.Run("short persisted agent token", func(t *testing.T) {
		env, stateRoot, _ := covR2OwnerProductionEnv(t)
		// Valid base64url decoding to 3 bytes: only the 32-byte length check refuses it.
		short := append([]byte(base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})), '\n')
		tokenPath := covR2OwnerPlantAgentToken(t, stateRoot, short)
		owner, err := NewProductionOwner(context.Background(), "test", environ(env))
		if owner != nil || !errors.Is(err, ErrHostInvalid) {
			t.Fatalf("owner=%v err=%v, want nil + ErrHostInvalid", owner, err)
		}
		covR2OwnerAssertTokenUnchanged(t, tokenPath, short)
		covR2OwnerAssertNoStore(t, stateRoot)
	})

	t.Run("non-loopback listen address", func(t *testing.T) {
		env, stateRoot, _ := covR2OwnerProductionEnv(t)
		valid := append([]byte(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))), '\n')
		tokenPath := covR2OwnerPlantAgentToken(t, stateRoot, valid)
		env["PAPERBOAT_RUNTIME_LISTEN_ADDRESS"] = "0.0.0.0:9999"
		owner, err := NewProductionOwner(context.Background(), "test", environ(env))
		if owner != nil || !errors.Is(err, ErrHostInvalid) {
			t.Fatalf("owner=%v err=%v, want nil + ErrHostInvalid", owner, err)
		}
		covR2OwnerAssertTokenUnchanged(t, tokenPath, valid)
		covR2OwnerAssertNoStore(t, stateRoot)
	})
}
