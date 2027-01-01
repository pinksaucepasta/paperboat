package runtime

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"
)

// The server mints credentials by class and the computer accepts them by class, each from its own list, and each side's
// tests sign with fixtures of their own. The two lists are read from their sources: a class or scope the server mints
// for a computer and the computer does not ask for fails here.
func TestEveryClassTheServerMintsForAComputerIsAccepted(t *testing.T) {
	files := token.NewFileSet()
	parse := func(path string) *ast.File {
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		if err := printer.Fprint(&b, files, n); err != nil {
			t.Fatal(err)
		}
		return strings.Trim(b.String(), `"`)
	}

	// mint.credentialPolicies: class to its fixed scopes ("" when the scope is chosen per credential).
	minted := map[string]string{}
	ast.Inspect(parse("../../../../server/internal/mint/mint.go"), func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || spec.Names[0].Name != "credentialPolicies" {
			return true
		}
		for _, element := range spec.Values[0].(*ast.CompositeLit).Elts {
			entry := element.(*ast.KeyValueExpr)
			fields := map[string]string{}
			for _, field := range entry.Value.(*ast.CompositeLit).Elts {
				pair := field.(*ast.KeyValueExpr)
				fields[text(pair.Key)] = text(pair.Value)
			}
			if fields["audience"] == "paperboat-machine" {
				minted[text(entry.Key)] = fields["scopes"]
			}
		}
		return false
	})

	// The resolver: each case's base.CredentialClass with the base.Scopes beside it, and the terminal classes.
	accepted := map[string]string{}
	resolver := parse("static_auth.go")
	ast.Inspect(resolver, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CaseClause:
			class, scopes := "", ""
			for _, statement := range node.Body {
				if assign, ok := statement.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
					switch text(assign.Lhs[0]) {
					case "base.CredentialClass":
						class = text(assign.Rhs[0])
					case "base.Scopes":
						scopes = text(assign.Rhs[0])
					}
				}
			}
			if class != "" && (scopes != "" || accepted[class] == "") {
				accepted[class] = scopes
			}
		case *ast.FuncDecl:
			if node.Name.Name == "terminalCredentialClass" {
				ast.Inspect(node, func(inner ast.Node) bool {
					if result, ok := inner.(*ast.ReturnStmt); ok {
						accepted[text(result.Results[0])] = ""
					}
					return true
				})
			}
		}
		return true
	})

	if len(minted) < 18 || len(accepted) < 18 {
		t.Fatalf("read %d minted and %d accepted classes; the parser lost most of them", len(minted), len(accepted))
	}
	for class, scopes := range minted {
		asked, ok := accepted[class]
		if !ok {
			t.Errorf("the server mints %s for a computer, which the computer never asks for", class)
		} else if scopes != "" && asked != "" && asked != scopes {
			t.Errorf("%s: the server mints %s, the computer asks for %s", class, scopes, asked)
		}
	}
	for class := range accepted {
		if _, ok := minted[class]; !ok && class != "r.terminalCredentialClass()" {
			t.Errorf("the computer asks for %s, which the server never mints for a computer", class)
		}
	}
}
