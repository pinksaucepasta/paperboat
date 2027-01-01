package selector

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestLinesShowAllWhenFewElseCountTheRest(t *testing.T) {
	var lines []string
	for i := range 20 {
		lines = append(lines, fmt.Sprintf("change %d", i+1))
	}
	frame := func(lines []string, height int) string {
		return ansi.Strip(RenderFrame(Options{Title: "Save your changes?", Lines: lines, Items: []Item{{ID: "save", Title: "Save"}, {ID: "discard", Title: "Discard"}, {ID: "keep", Title: "Keep editing"}}}, 80, height))
	}
	if few := frame(lines[:3], 24); !strings.Contains(few, "change 3") || strings.Contains(few, "more") {
		t.Fatalf("few:\n%s", few)
	}
	many := frame(lines, 24)
	if !strings.Contains(many, "change 11\nand 9 more") || strings.Contains(many, "change 12\n") {
		t.Fatalf("many:\n%s", many)
	}
	if short := frame(lines, 12); !strings.Contains(short, "Keep editing") || !strings.Contains(short, "and 18 more") {
		t.Fatalf("short terminal:\n%s", short)
	}
}
