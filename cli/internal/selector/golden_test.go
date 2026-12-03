package selector

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/*.golden")

// TestMenuGolden pins the look of a menu (selection bar, colours, footer) on a dark
// terminal, a light one and with NO_COLOR, in UTF-8 and ASCII locales. Run with -update
// after an intended change and review the diff.
func TestMenuGolden(t *testing.T) {
	known, light := backgroundKnown.Load(), lightBackground.Load()
	t.Cleanup(func() { backgroundKnown.Store(known); lightBackground.Store(light) })
	items := []Item{
		{ID: "machines", Title: "Machines", Description: "Connect, send files, and manage your computers"},
		{ID: "sessions", Title: "Terminal sessions", Description: "Attach, rename, share, or close durable sessions"},
		{ID: "customize", Title: "Customize", Description: "Make this CLI yours: shortcuts, appearance, keys, and layout"},
	}
	for _, c := range []struct {
		name, lang, noColor string
		light               bool
	}{{"dark", "en_US.UTF-8", "", false}, {"light", "en_US.UTF-8", "", true}, {"mono-ascii", "C", "1", false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LC_ALL", c.lang)
			t.Setenv("NO_COLOR", c.noColor)
			backgroundKnown.Store(true)
			lightBackground.Store(c.light)
			ctx := preferences.WithContext(context.Background(), preferences.Default())
			choices := NewModel(items, 8)
			choices.Move(1)
			got := chooserModel{options: Options{Title: "Paperboat", Subtitle: "Personal workspace", Context: ctx}, choices: choices, width: 72, height: 14}.render()
			if out := os.Getenv("PB_TUI_SHOT_DIR"); out != "" {
				_ = os.WriteFile(filepath.Join(out, "menu-"+c.name+".ans"), []byte(got), 0o644)
			}
			path := filepath.Join("testdata", "menu-"+c.name+".golden")
			if *updateGolden {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (run with -update): %v", err)
			}
			if got != string(want) {
				t.Fatalf("menu changed; run go test -run TestMenuGolden -update and review\n got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
