package hostruntimecmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Every progress line goes through pair_step.go. Printing a literal ending in "..." directly leaves a
// step that takes time without a loader: use StartStep, StartWaitStep or newPairStep.
func TestNoProgressLineIsPrintedOutsideTheStepHelper(t *testing.T) {
	root := filepath.Join("..", "..")
	printers := map[string]bool{"Fprint": true, "Fprintf": true, "Fprintln": true, "Print": true, "Printf": true, "Println": true}
	ellipsis := regexp.MustCompile(`(\.\.\.|…)\n?$`)
	fileSet := token.NewFileSet()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fileSet, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !printers[selector.Sel.Name] {
				return true
			}
			for _, argument := range call.Args {
				literal, ok := argument.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				if text, err := strconv.Unquote(literal.Value); err == nil && ellipsis.MatchString(text) {
					found = append(found, fileSet.Position(literal.Pos()).String()+": "+strings.TrimSpace(text))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range found {
		t.Errorf("progress line printed outside the step helper (use StartStep, StartWaitStep or newPairStep): %s", site)
	}
}
