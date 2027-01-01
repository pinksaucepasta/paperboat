package mobile

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The app names its core methods and their arguments as strings in Dart, Kotlin passes most of them through, and Go
// reads them from a map. Nothing compiles across that, so every name the app can send is read here from the sender's
// own sources: a method or argument nobody receives fails this test.

const (
	dartChannelFile = "../../mobile/lib/core/channel_core.dart"
	kotlinDir       = "../../mobile/android/app/src/main/kotlin/cloud/paperboat/app"
)

// Arguments the app sends and the core does not read, each with why that is right.
var unreadArguments = map[string]string{
	// The machine that sends finds out by itself that the destination is a phone (machineInboxSend).
	"machines.inboxSend phone": "the sending machine discovers a phone destination",
}

func TestEveryAppCallHasAReceiver(t *testing.T) {
	dart := dartCalls(t)
	if len(dart) < 80 {
		t.Fatalf("read %d methods from %s; the parser lost most of them", len(dart), dartChannelFile)
	}
	core := goHandlers(t)
	branches, direct := kotlinCalls(t)
	for method, keys := range dart {
		read, inCore := core[method]
		local, inKotlin := branches[method]
		if !inCore && !inKotlin {
			t.Errorf("Dart calls %q: no Kotlin branch and no core method", method)
		}
		for key := range keys {
			if inCore && !read[key] && !local[key] && unreadArguments[method+" "+key] == "" {
				t.Errorf("Dart sends %q to %q, which nothing reads", key, method)
			}
		}
		for key := range local {
			if !keys[key] {
				t.Errorf("Kotlin reads %q of %q, which Dart never sends", key, method)
			}
		}
	}
	for method := range core {
		if dart[method] == nil && !direct[method] {
			t.Errorf("core method %q: neither Dart nor Kotlin calls it", method)
		}
	}
	for method := range direct {
		if core[method] == nil {
			t.Errorf("Kotlin calls %q, which the core does not have", method)
		}
	}
}

func source(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// dartCalls maps every method the app sends to the argument names it sends.
func dartCalls(t *testing.T) map[string]map[string]bool {
	text := source(t, dartChannelFile)
	call := regexp.MustCompile(`\b_call(?:Kept)?\(`)
	name := regexp.MustCompile(`'([a-z][A-Za-z]*\.[A-Za-z]+)'`)
	key := regexp.MustCompile(`'(\w+)':`)
	named := regexp.MustCompile(`(?s)final args = [^{;]*\{(.*?)\};`)
	out := map[string]map[string]bool{}
	for _, at := range call.FindAllStringIndex(text, -1) {
		depth, end := 1, at[1]
		for ; end < len(text) && depth > 0; end++ {
			switch text[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		body := text[at[1]:end]
		method := name.FindStringSubmatch(body)
		if method == nil {
			continue // the declarations, and _callKept's own call
		}
		if regexp.MustCompile(`\bargs\b`).MatchString(body) {
			all := named.FindAllStringSubmatch(text[:at[0]], -1)
			if len(all) == 0 {
				t.Fatalf("%s: no declaration of args before the call of %s", dartChannelFile, method[1])
			}
			body += all[len(all)-1][1]
		}
		if out[method[1]] == nil {
			out[method[1]] = map[string]bool{}
		}
		for _, found := range key.FindAllStringSubmatch(body, -1) {
			out[method[1]][found[1]] = true
		}
	}
	return out
}

// kotlinCalls reads the channel's branches with the arguments each reads, and the core methods Kotlin calls itself.
func kotlinCalls(t *testing.T) (branches map[string]map[string]bool, direct map[string]bool) {
	branches, direct = map[string]map[string]bool{}, map[string]bool{}
	called := regexp.MustCompile(`\.call\("([A-Za-z.]+)"`)
	files := 0
	err := filepath.WalkDir(kotlinDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".kt") {
			return err
		}
		files++
		for _, found := range called.FindAllStringSubmatch(source(t, path), -1) {
			direct[found[1]] = true
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("read %d Kotlin files: %v", files, err)
	}
	text := source(t, kotlinDir+"/core/CorePlugin.kt")
	from := strings.Index(text, "fun onMethodCall")
	to := strings.Index(text, "else -> parse(core().call(method,")
	if from < 0 || to < from {
		t.Fatal("CorePlugin.kt: onMethodCall and its passthrough branch are not where this test looks")
	}
	branch := regexp.MustCompile(`(?m)^\s*("[A-Za-z.]+"(?:, "[A-Za-z.]+")*) ->`)
	argument := regexp.MustCompile(`args\["(\w+)"\]`)
	region := text[from:to]
	found := branch.FindAllStringSubmatchIndex(region, -1)
	for i, at := range found {
		end := len(region)
		if i+1 < len(found) {
			end = found[i+1][0]
		}
		for _, quoted := range strings.Split(region[at[2]:at[3]], ", ") {
			method := strings.Trim(quoted, `"`)
			if branches[method] == nil {
				branches[method] = map[string]bool{}
			}
			for _, key := range argument.FindAllStringSubmatch(region[at[1]:end], -1) {
				branches[method][key[1]] = true
			}
		}
	}
	return branches, direct
}

// goHandlers maps every method of Core.methods() to the argument names its handler reads, helpers included.
func goHandlers(t *testing.T) map[string]map[string]bool {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string][]*ast.FuncDecl{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			if f, ok := declaration.(*ast.FuncDecl); ok {
				functions[f.Name.Name] = append(functions[f.Name.Name], f)
			}
		}
	}
	out := map[string]map[string]bool{}
	for _, methods := range functions["methods"] {
		ast.Inspect(methods, func(n ast.Node) bool {
			entry, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			name, ok := literal(entry.Key)
			if !ok {
				return true
			}
			out[name] = map[string]bool{}
			switch value := entry.Value.(type) {
			case *ast.SelectorExpr:
				for _, f := range functions[value.Sel.Name] {
					if args := firstArguments(f.Type); args != "" {
						readKeys(functions, f.Body, args, out[name], map[string]bool{})
					}
				}
			case *ast.FuncLit:
				if args := firstArguments(value.Type); args != "" {
					readKeys(functions, value.Body, args, out[name], map[string]bool{})
				}
			}
			return false
		})
	}
	if len(out) == 0 {
		t.Fatal("found no core methods")
	}
	return out
}

func literal(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

// firstArguments is the name of the function's `arguments` parameter.
func firstArguments(f *ast.FuncType) string {
	for _, field := range f.Params.List {
		if kind, ok := field.Type.(*ast.Ident); ok && kind.Name == "arguments" && len(field.Names) > 0 {
			return field.Names[0].Name
		}
	}
	return ""
}

// readKeys collects a["k"], a.str("k") and a.integer("k"), following a into the helpers it is handed to.
func readKeys(functions map[string][]*ast.FuncDecl, body ast.Node, args string, out, seen map[string]bool) {
	is := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == args }
	follow := func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, f := range functions[name] {
			inner := firstArguments(f.Type)
			if f.Recv != nil && len(f.Recv.List[0].Names) > 0 {
				if kind, ok := f.Recv.List[0].Type.(*ast.Ident); ok && kind.Name == "arguments" {
					inner = f.Recv.List[0].Names[0].Name
				}
			}
			if inner != "" {
				readKeys(functions, f.Body, inner, out, seen)
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IndexExpr:
			if key, ok := literal(node.Index); ok && is(node.X) {
				out[key] = true
			}
		case *ast.CallExpr:
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok && is(selector.X) {
				if name := selector.Sel.Name; (name == "str" || name == "integer") && len(node.Args) == 1 {
					if key, ok := literal(node.Args[0]); ok {
						out[key] = true
					}
				} else {
					follow(name)
				}
			}
			for _, argument := range node.Args {
				if !is(argument) {
					continue
				}
				switch called := node.Fun.(type) {
				case *ast.Ident:
					follow(called.Name)
				case *ast.SelectorExpr:
					follow(called.Sel.Name)
				}
			}
		}
		return true
	})
}
