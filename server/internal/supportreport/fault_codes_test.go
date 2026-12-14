package supportreport

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// codeArgs names the httpapi error writers and which of their arguments are error codes.
var codeArgs = map[string][]int{
	"writeError": {3}, "writeErrorDetails": {3}, "writePreviewTunnelError": {3}, "writePreviewTunnelErrorDetails": {3},
	"writePreviewTunnelErrorWithDiagnosticCode": {3, 4}, "writePreviewTunnelErrorFull": {3, 4},
}

// ProjectFault turns a code missing from knownFaultCodes into internal_error, so a specific 503 such as
// machine_unreachable was reported as a bug in prod. Every code httpapi passes to its writers as a string
// literal or a package-level string constant must be known.
func TestEveryHTTPErrorCodeIsKnown(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "httpapi", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("httpapi sources: %v %v", files, err)
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	constants := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, file)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				for i, ident := range value.Names {
					if i < len(value.Values) {
						if lit, ok := value.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							constants[ident.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	missing := map[string]string{}
	checked := 0
	for _, file := range parsed {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			for _, index := range codeArgs[fn.Name] {
				if index >= len(call.Args) {
					continue
				}
				code := ""
				switch arg := call.Args[index].(type) {
				case *ast.BasicLit:
					code, _ = strconv.Unquote(arg.Value)
				case *ast.Ident:
					code = constants[arg.Name]
				}
				if code == "" {
					continue
				}
				checked++
				if !knownFaultCode(code) {
					missing[code] = fset.Position(call.Pos()).String()
				}
			}
			return true
		})
	}
	if checked < 100 {
		t.Fatalf("only %d error codes found; the scan no longer sees the httpapi writers", checked)
	}
	var codes []string
	for code := range missing {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		t.Errorf("code %q (first written at %s) is missing from knownFaultCodes", code, missing[code])
	}
}
