//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Restored from main (update_manuals_unix_test.go): root never creates or writes the system manual directory below
// an ancestor another account can change. The temporary directory's ancestry (a sticky, world-writable /tmp, a
// test-user-owned folder) is exactly such an ancestry, so nothing may be created below it, whoever runs the test.
func TestSystemManualDirectoryRejectsUnsafeAncestor(t *testing.T) {
	root := t.TempDir()
	if err := prepareSystemManualDirectory(filepath.Join(root, "uncreated", "man1")); err == nil {
		t.Fatal("accepted a writable or user-owned ancestor")
	}
	if _, err := os.Lstat(filepath.Join(root, "uncreated")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a descendant under an unsafe ancestor: %v", err)
	}
	// The root install step goes through the same check: no manual is written there either.
	manuals := filepath.Join(root, "share", "man")
	if err := installSystemManuals(manuals); !errors.Is(err, errUnsafeManualDirectory) {
		t.Fatalf("the root install step below an unsafe ancestor: err=%v, want errUnsafeManualDirectory", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "share")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the root install step created a directory below an unsafe ancestor: %v", err)
	}
	if err := prepareSystemManualDirectory("relative/man1"); err == nil {
		t.Fatal("accepted a relative manual directory")
	}
}

// The guard above only protects production if the root install step routes through it: installServiceAsRoot
// must call installSystemManuals (which prepares the directory) for the system manual directory, never
// documentation.Install directly below an unchecked ancestor. InstallService has
// no test seam — it copies the binary, writes the unit and starts it — so the wiring is pinned in the source,
// as windows_ssh_before_runtime_windows_test.go pins its install ordering.
func TestInstallServiceAsRootUsesGuardedManualInstall(t *testing.T) {
	_, testFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test source path")
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(testFile), "install_unix.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, declaration := range parsed.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == "installServiceAsRoot" {
			body = function.Body
			break
		}
	}
	if body == nil {
		t.Fatal("installServiceAsRoot production entry point was not found")
	}
	guarded, direct := false, false
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "installSystemManuals" && len(call.Args) == 1 {
				if argument, ok := call.Args[0].(*ast.SelectorExpr); ok && argument.Sel.Name == "ManualDirectory" {
					if qualifier, ok := argument.X.(*ast.Ident); ok && qualifier.Name == "hostinstall" {
						guarded = true
					}
				}
			}
		case *ast.SelectorExpr:
			if fun.Sel.Name == "Install" {
				if qualifier, ok := fun.X.(*ast.Ident); ok && qualifier.Name == "documentation" {
					direct = true
				}
			}
		}
		return true
	})
	if !guarded || direct {
		t.Fatalf("installServiceAsRoot guarded_manuals=%v direct_documentation_install=%v: the root install step must install the system manuals through installSystemManuals, which prepares the directory below a root-owned ancestor", guarded, direct)
	}
}
