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
	"writeError": {3}, "writeErrorDetails": {3}, "writeTunnelAPIError": {3}, "writeTunnelErrorDetails": {3},
	"writeTunnelAPIErrorWithDiagnosticCode": {3, 4}, "writeTunnelErrorFull": {3, 4},
}

func codeName(name string) bool { return name == "code" || strings.HasSuffix(name, "Code") }

// packageStrings reads the string constants of the packages under patterns, as "package.Name".
func packageStrings(t *testing.T, fset *token.FileSet, patterns ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, pattern := range patterns {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v %v", pattern, files, err)
		}
		for _, name := range files {
			file, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					value := spec.(*ast.ValueSpec)
					for i := range min(len(value.Names), len(value.Values)) {
						if lit, ok := value.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							out[file.Name.Name+"."+value.Names[i].Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			}
		}
	}
	return out
}

// ProjectFault turns a code missing from knownFaultCodes into internal_error, so a specific 503 such as
// machine_unreachable was reported as a bug in prod, and the golden run of 2026-12-17 recorded 38 expected 400s
// (device-flow authorization_pending, force_confirmation_required) as internal_error. Every code httpapi writes
// must be known: string literals and package constants passed to the writers or to any helper's code parameter,
// assigned to a variable named code/…Code, or set as the Code of an …Error literal (auth.DeviceError carries
// device-flow codes to the writers).
func TestEveryHTTPErrorCodeIsKnown(t *testing.T) {
	var files []string
	for _, dir := range []string{"httpapi", "auth"} {
		matched, err := filepath.Glob(filepath.Join("..", dir, "*.go"))
		if err != nil || len(matched) == 0 {
			t.Fatalf("%s sources: %v %v", dir, matched, err)
		}
		files = append(files, matched...)
	}
	extension, err := filepath.Glob("../../ee/routes/*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, extension...)
	fset := token.NewFileSet()
	var parsed []*ast.File
	constants := packageStrings(t, fset, "../*/*.go", "../../../shared/*/*.go")
	args := map[string][]int{}
	for name, indexes := range codeArgs {
		args[name] = indexes
	}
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
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				index := 0
				for _, field := range fn.Type.Params.List {
					for _, param := range field.Names {
						if typ, ok := field.Type.(*ast.Ident); ok && typ.Name == "string" && codeName(param.Name) {
							args[fn.Name.Name] = append(args[fn.Name.Name], index)
						}
						index++
					}
				}
				continue
			}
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
	check := func(expr ast.Expr) {
		code := ""
		switch arg := expr.(type) {
		case *ast.BasicLit:
			if arg.Kind == token.STRING {
				code, _ = strconv.Unquote(arg.Value)
			}
		case *ast.Ident:
			code = constants[arg.Name]
		case *ast.SelectorExpr: // recording.ErrorShareEnded, signin.ErrWrongCode
			if pkg, ok := arg.X.(*ast.Ident); ok {
				code = constants[pkg.Name+"."+arg.Sel.Name]
			}
		}
		if code == "" {
			return
		}
		checked++
		if !knownFaultCode(code) {
			missing[code] = fset.Position(expr.Pos()).String()
		}
	}
	pairs := func(names []ast.Expr, values []ast.Expr) {
		if len(names) != len(values) {
			return
		}
		for i, name := range names {
			if ident, ok := name.(*ast.Ident); ok && codeName(ident.Name) {
				check(values[i])
			}
		}
	}
	for _, file := range parsed {
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.Ident); ok {
					for _, index := range args[fn.Name] {
						if index < len(n.Args) {
							check(n.Args[index])
						}
					}
				}
			case *ast.AssignStmt:
				pairs(n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(n.Names))
				for i, name := range n.Names {
					names[i] = name
				}
				pairs(names, n.Values)
			case *ast.CompositeLit:
				if table, ok := n.Type.(*ast.MapType); ok { // signInRefusals: a table keyed by the error, whose text is the code
					if key, ok := table.Key.(*ast.SelectorExpr); ok && key.Sel.Name == "Error" {
						for _, element := range n.Elts {
							check(element.(*ast.KeyValueExpr).Key)
						}
					}
					return true
				}
				typeName := ""
				switch typ := n.Type.(type) {
				case *ast.Ident:
					typeName = typ.Name
				case *ast.SelectorExpr:
					typeName = typ.Sel.Name
				}
				if !strings.HasSuffix(typeName, "Error") {
					return true
				}
				for _, element := range n.Elts {
					if kv, ok := element.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Code" {
							check(kv.Value)
						}
					}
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

// reportArgs names this package's reporters and which argument is the code; any server package may call them.
var reportArgs = map[string]int{
	"ProjectFault": 4, "ProjectFaultWithStack": 4, "CaptureFromContext": 4, "ObserveFromContext": 4,
	"RecordReferencedFromContext": 3, "CaptureStreak": 5,
}

// A literal code handed to a reporter from any server package must be known too (machine_access_denied_audit_failed
// and renewal_refusal_storm were reported as internal_error).
func TestEveryReportedCodeIsKnown(t *testing.T) {
	var files []string
	for _, pattern := range []string{"../*/*.go", "../*/*/*.go", "../../cmd/*/*.go", "../../ee/*.go", "../../ee/*/*.go"} {
		matched, _ := filepath.Glob(pattern)
		files = append(files, matched...)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != "supportreport" {
				return true
			}
			index, ok := reportArgs[sel.Sel.Name]
			if !ok || index >= len(call.Args) {
				return true
			}
			if lit, ok := call.Args[index].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				code, _ := strconv.Unquote(lit.Value)
				checked++
				if !knownFaultCode(code) {
					t.Errorf("code %q (%s) is missing from knownFaultCodes", code, fset.Position(lit.Pos()))
				}
			}
			return true
		})
	}
	if checked < 20 {
		t.Fatalf("only %d reported codes found; the scan no longer sees the reporters", checked)
	}
}
