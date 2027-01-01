package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// callsIn reports whether function fn in file calls name (a plain or package-qualified call).
func callsIn(t *testing.T, file, fn, name string) bool {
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
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				found = found || fun.Name == name
			case *ast.SelectorExpr:
				found = found || fun.Sel.Name == name
			}
			return true
		})
		return found
	}
	t.Fatalf("%s not found in %s", fn, file)
	return false
}

// The cleanup steps are unit-tested on their own; this keeps uninstall calling them.
func TestUninstallStillCallsEveryG07CleanupStep(t *testing.T) {
	for _, want := range []struct{ fn, call string }{
		{"uninstallCommand", "stopServiceForUninstall"}, // paperboatd stops both children (OpUninstall)
		{"uninstallCommand", "refuseForegroundDaemonAsPID1"},
		{"uninstallCommand", "stopForegroundDaemons"}, // a no-systemd pb daemon --foreground outlives OpUninstall
		{"uninstallCommand", "RemoveUserSupervisor"},  // the detached user supervisor's definition
		{"uninstallCommand", "cleanAccount"},          // AI agents, sign-ins and folders in the login user's account
		{"uninstallCommand", "AddRerunArgs"},          // where that account really keeps them
		{"uninstallCommand", "RemoveStartLog"},
		{"purgeUserPaperboatState", "removeSessionOwnerRuntime"},
	} {
		if !callsIn(t, "uninstall_command.go", want.fn, want.call) {
			t.Errorf("%s no longer calls %s: uninstall would leave G-07 leftovers", want.fn, want.call)
		}
	}
}

// The runtime step removes the record of the OpenSSH that stays, so uninstall reads it first.
func TestUninstallReadsTheKeptOpenSSHBeforeItsSteps(t *testing.T) {
	source, err := os.ReadFile("uninstall_command.go")
	if err != nil {
		t.Fatal(err)
	}
	read, steps := strings.Index(string(source), "platformKeptOpenSSH()"), strings.Index(string(source), "performUninstallCleanupShowing(command")
	if read < 0 || steps < read || strings.Count(string(source), "platformKeptOpenSSH()") != 1 {
		t.Fatalf("the record is read at %d, the steps start at %d", read, steps)
	}
}
