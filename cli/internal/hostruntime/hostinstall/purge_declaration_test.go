//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Restored from main 15fc66e584 TestWindowsPurgeRemovesUnregisteredOwnedDeclaration
// (hostinstall/purge_declaration_windows_test.go) onto purgeServiceDeclarations
// (purge_sweep_plan.go:137). The plan file is //go:build !windows, so this runs as a pure-plan
// test on linux||darwin like purge_sweep_plan_test.go; a windows-tagged test cannot reference it.
// Its remove step mirrors the declaration validation WindowsController.Remove performs upstream
// (readWindowsServiceDefinitionForRemoval: a "{}" declaration has no schema, name or arguments and
// is refused with ErrInvalidDefinition before SCM is touched; an absent or unregistered declaration
// succeeds, as Remove does when SCM does not have the service). The purge must delete the declaration
// file only on that success: a malformed owned declaration is refused, the refusal is surfaced, and
// the file is left byte-unchanged.
// Mutation that fails it: purgeServiceDeclarations removing the declaration even when remove refuses.
func TestWindowsPurgeRemovesUnregisteredOwnedDeclaration(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, service.WindowsLocalDaemonName+".json")
	remove := func(_ context.Context, candidate string) error {
		body, err := os.ReadFile(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var declaration struct {
			Schema    string   `json:"schema"`
			Name      string   `json:"name"`
			Arguments []string `json:"arguments"`
		}
		if err := json.Unmarshal(body, &declaration); err != nil ||
			declaration.Schema != "paperboat.windows-service/v1" ||
			!strings.EqualFold(declaration.Name, strings.TrimSuffix(filepath.Base(candidate), ".json")) ||
			len(declaration.Arguments) == 0 {
			return service.ErrInvalidDefinition
		}
		return nil
	}

	valid, err := json.Marshal(map[string]any{
		"schema": "paperboat.windows-service/v1", "name": service.WindowsLocalDaemonName,
		"arguments": []string{"daemon", "__runtime-local-daemon"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := purgeServiceDeclarations(context.Background(), directory, "", remove); err != nil {
		t.Fatalf("purge of an unregistered owned declaration: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful purge retained owned declaration: %v", err)
	}

	malformed := []byte("{}")
	if err := os.WriteFile(path, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	err = purgeServiceDeclarations(context.Background(), directory, "", remove)
	if err == nil {
		t.Fatal("malformed owned declaration was accepted for deletion")
	}
	if !errors.Is(err, service.ErrInvalidDefinition) || errors.Is(err, service.ErrUndeclaredService) {
		t.Fatalf("malformed owned declaration refusal = %v, want ErrInvalidDefinition (not the leave-to-sweep ErrUndeclaredService)", err)
	}
	retained, readErr := os.ReadFile(path)
	if readErr != nil || string(retained) != string(malformed) {
		t.Fatalf("refused declaration must remain byte-unchanged: bytes=%q error=%v", retained, readErr)
	}
}
