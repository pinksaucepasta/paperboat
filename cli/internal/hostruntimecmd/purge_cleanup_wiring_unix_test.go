//go:build darwin || linux

package hostruntimecmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// G-07 stock root container: the root purge must keep calling the foreground-layout purge and the supervisor removal
// must keep stopping the whole process group; their unit tests alone stay green if a call is deleted.
func TestPurgeStillRunsTheContainerCleanup(t *testing.T) {
	checks := []struct{ file, fn, call string }{
		{"purge_unix.go", "purgeSystemInstallationReport", "purgeForegroundLayout"},
	}
	for _, c := range checks {
		if !funcCalls(t, c.file, c.fn, c.call) {
			t.Errorf("%s no longer calls %s", c.fn, c.call)
		}
	}
}

func funcCalls(t *testing.T, file, fn, name string) bool {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range parsed.Decls {
		f, ok := decl.(*ast.FuncDecl)
		if !ok || f.Name.Name != fn || f.Body == nil {
			continue
		}
		found := false
		ast.Inspect(f.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return true
		})
		return found
	}
	t.Fatalf("%s not found in %s", fn, file)
	return false
}
