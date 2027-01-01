package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// Every action the menu can name, read from where the menu names them, is one the feed knows.
func TestTrayFeedKnowsEveryActionOfTheMenu(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/tray/model.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	ast.Inspect(file, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ValueSpec); ok && strings.HasPrefix(spec.Names[0].Name, "Action") && len(spec.Values) == 1 {
			if literal, ok := spec.Values[0].(*ast.BasicLit); ok {
				action, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				actions = append(actions, action)
			}
		}
		return true
	})
	if len(actions) < 20 {
		t.Fatalf("read %d menu actions; the parser lost most of them", len(actions))
	}
	for _, action := range actions {
		if action == tray.ActionQuit { // the menu bar app quits itself and sends nothing
			continue
		}
		f, _, out := readyFeed(t)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		f.click(ctx, action)
		cancel()
		for _, note := range out.notifications(t) {
			if strings.Contains(note.Body, "unknown to this pb") {
				t.Errorf("the menu offers %q, which the feed does not know", action)
			}
		}
	}
}
