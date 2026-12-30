package selector

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func press(t *testing.T, model chooserModel, keys ...tea.KeyPressMsg) (chooserModel, tea.Cmd) {
	t.Helper()
	var command tea.Cmd
	for _, key := range keys {
		var next tea.Model
		next, command = model.Update(key)
		model = next.(chooserModel)
	}
	return model, command
}

func plainLines(model chooserModel) []string {
	return strings.Split(ansi.Strip(model.render()), "\n")
}

func TestGroupsShowHeadingsUntilSomethingIsTyped(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	model := newChooser(Options{Title: "Home", Items: []Item{
		{ID: "a", Title: "api", Group: "Sessions"}, {ID: "b", Title: "build", Group: "Machines"}, {ID: "c", Title: "cache", Group: "Machines"}}})
	lines := plainLines(model)
	want := []string{"Home", "", " Sessions", " │ api", "", " Machines", "   build", "   cache"}
	for index, line := range want {
		if strings.TrimRight(lines[index], " ") != line {
			t.Fatalf("line %d = %q, want %q", index, lines[index], line)
		}
	}
	// Mouse rows follow the headings.
	for row, id := range map[int]string{3: "a", 6: "b", 7: "c"} {
		position, ok := model.itemAtRow(row)
		if !ok || model.choices.at(position).ID != id {
			t.Errorf("row %d hit %d %v, want %s", row, position, ok, id)
		}
	}
	for _, row := range []int{1, 2, 4, 5, 8} {
		if _, ok := model.itemAtRow(row); ok {
			t.Errorf("row %d is a heading or blank but was clickable", row)
		}
	}
	model, _ = press(t, model, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if view := strings.Join(plainLines(model), "\n"); strings.Contains(view, "Machines") || !strings.Contains(view, "cache") {
		t.Fatalf("filtered view keeps headings: %q", view)
	}
}

func TestSelectionStaysOnScreenInAGroupedList(t *testing.T) {
	var items []Item
	for index := range 40 {
		items = append(items, Item{ID: string(rune('A' + index)), Title: "row", Group: string(rune('a' + index/3))})
	}
	for _, height := range []int{5, 7, 10, 24} {
		model := newChooser(Options{Title: "Home", Items: items})
		model.resize(40, height)
		for range 2 * len(items) {
			model, _ = press(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
			if model.choices.selected < model.choices.offset || model.choices.selected >= model.choices.end() {
				t.Fatalf("height %d: selection %d outside %d..%d", height, model.choices.selected, model.choices.offset, model.choices.end())
			}
			lines := plainLines(model)
			if len(lines) != height || (height > 5 && !strings.Contains(strings.Join(lines, "\n"), "row")) {
				t.Fatalf("height %d drew %d lines", height, len(lines))
			}
		}
	}
}

func TestEscClearsTheFilterBeforeItLeaves(t *testing.T) {
	model := newChooser(Options{Title: "Home", Items: []Item{{ID: "a", Title: "api"}, {ID: "b", Title: "build"}}})
	model, command := press(t, model, tea.KeyPressMsg{Code: 'b', Text: "b"}, tea.KeyPressMsg{Code: tea.KeyEscape})
	if command != nil || model.canceled || model.input.Value() != "" || len(model.choices.visible) != 2 {
		t.Fatalf("first Esc: canceled=%v filter=%q", model.canceled, model.input.Value())
	}
	if model, command = press(t, model, tea.KeyPressMsg{Code: tea.KeyEscape}); command == nil || !model.canceled {
		t.Fatal("second Esc did not leave")
	}
}

func TestQuestionMarkListsEveryKeyAndSlashFilters(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	model := newChooser(Options{Title: "Home", Select: "connect", Back: "quit", Keys: []Key{{Key: "tab", Action: "more", Desc: "actions"}, {Key: "ctrl+e", Action: "email", Desc: "show email"}}, Items: []Item{{ID: "a", Title: "api"}, {ID: "b", Title: "build"}}})
	model, _ = press(t, model, tea.KeyPressMsg{Code: '?', Text: "?"})
	view := strings.Join(plainLines(model), "\n")
	for _, want := range []string{"Enter", "connect", "Tab", "actions", "Ctrl+E", "show email", "↑/↓", "Esc", "quit", "Ctrl+C"} {
		if !strings.Contains(view, want) {
			t.Errorf("key list misses %q:\n%s", want, view)
		}
	}
	model, command := press(t, model, tea.KeyPressMsg{Code: tea.KeyEnter})
	if command != nil || model.help || model.confirmed {
		t.Fatal("a key in the key list must only close it")
	}
	model, _ = press(t, model, tea.KeyPressMsg{Code: '/', Text: "/"}, tea.KeyPressMsg{Code: 'b', Text: "b"})
	if item, _ := model.choices.Selected(); item.ID != "b" || len(model.choices.visible) != 1 {
		t.Fatalf("/b selected %q of %d", item.ID, len(model.choices.visible))
	}
	if model, _ = press(t, model, tea.KeyPressMsg{Code: '?', Text: "?"}); model.help {
		t.Fatal("? inside a filter must be typed, not open the key list")
	}
}

func TestValueRowsChangeInPlace(t *testing.T) {
	values, at := []string{"Only you", "Your team", "Anyone"}, 0
	rows := func() []Item {
		return []Item{{ID: "access", Title: "Who can open it", Description: values[at], Cycles: true}, {ID: "share", Title: "Share"}}
	}
	model := newChooser(Options{Title: "Share", Items: rows(), Cycle: func(id string, delta int) []Item {
		if id == "access" {
			at = (at + delta + len(values)) % len(values)
		}
		return rows()
	}})
	for _, step := range []struct {
		key  tea.KeyPressMsg
		want string
	}{{tea.KeyPressMsg{Code: tea.KeyEnter}, "Your team"}, {tea.KeyPressMsg{Code: tea.KeyRight}, "Anyone"}, {tea.KeyPressMsg{Code: tea.KeyRight}, "Only you"}, {tea.KeyPressMsg{Code: tea.KeyLeft}, "Anyone"}} {
		var command tea.Cmd
		model, command = press(t, model, step.key)
		item, _ := model.choices.Selected()
		if command != nil || model.confirmed || item.ID != "access" || item.Description != step.want {
			t.Fatalf("%v: %+v confirmed=%v, want %q", step.key, item, model.confirmed, step.want)
		}
	}
	if model, command := press(t, model, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter}); command == nil || model.selected.ID != "share" {
		t.Fatal("Enter on an ordinary row must choose it")
	}
}

func TestRefreshKeepsTheFirstRowUntilTheUserMoves(t *testing.T) {
	model := newChooser(Options{Title: "Home", Items: []Item{{ID: "loading", Title: "Loading machines"}, {ID: "share", Title: "Share"}}})
	loaded := choicesRefreshed{items: []Item{{ID: "m1", Title: "studio"}, {ID: "share", Title: "Share"}}}
	next, _ := model.Update(loaded)
	if item, _ := next.(chooserModel).choices.Selected(); item.ID != "m1" {
		t.Fatalf("untouched cursor on %q, want the first row", item.ID)
	}
	model, _ = press(t, model, tea.KeyPressMsg{Code: tea.KeyDown})
	next, _ = model.Update(loaded)
	if item, _ := next.(chooserModel).choices.Selected(); item.ID != "share" {
		t.Fatalf("moved cursor jumped to %q", item.ID)
	}
}

func TestFooterKeepsEnterHelpAndEscAtEveryWidth(t *testing.T) {
	keys := []Key{{Key: "tab", Action: "more", Desc: "actions"}, {Key: "ctrl+s", Action: "share", Desc: "share a port"}, {Key: "ctrl+t", Action: "send", Desc: "send files"}}
	for _, width := range []int{minWidth, 40, 60, 80, 120} {
		model := newChooser(Options{Title: "Home", Select: "open", Back: "quit", Keys: keys, Items: []Item{{ID: "a", Title: "api"}}})
		model.resize(width, 24)
		footer := ansi.Strip(model.footer())
		if ansi.StringWidth(footer) > width {
			t.Errorf("width %d: footer is %d wide", width, ansi.StringWidth(footer))
		}
		for _, want := range []string{"Enter open", "?", "Esc"} {
			if !strings.Contains(footer, want) {
				t.Errorf("width %d: footer %q misses %q", width, footer, want)
			}
		}
	}
}

func TestLongTextIsReadableInFullBelowTheList(t *testing.T) {
	long := strings.Repeat("long-name-", 7) + "end"
	model := newChooser(Options{Title: "Machines", Items: []Item{{ID: "a", Title: long, Description: "Online"}, {ID: "b", Title: "short", Description: "Offline"}}})
	model.resize(60, 24)
	joined := strings.Join(plainLines(model), "")
	if !strings.Contains(joined, "end") || !strings.Contains(joined, "Online") {
		t.Fatalf("the cut name is nowhere in full: %q", joined)
	}
	for index, line := range plainLines(model) {
		if ansi.StringWidth(line) > 60 {
			t.Errorf("line %d is %d wide", index, ansi.StringWidth(line))
		}
	}
}

func TestLongTitleWrapsInsteadOfCutting(t *testing.T) {
	link := "https://quiet-river-7." + strings.Repeat("a", 40) + ".tunnel.example.test"
	model := newChooser(Options{Title: link, Items: []Item{{ID: "a", Title: "Copy link"}}})
	model.resize(40, 24)
	if joined := strings.ReplaceAll(strings.Join(plainLines(model), ""), " ", ""); !strings.Contains(joined, link) {
		t.Fatalf("link cut: %q", joined)
	}
	if position, ok := model.itemAtRow(len(model.top()) + 1); !ok || position != 0 {
		t.Fatal("mouse rows ignore the wrapped title")
	}
}

func TestReopenedMenuStartsOnTheRowItRan(t *testing.T) {
	end := BeginScreen(io.Discard)
	defer end()
	items := []Item{{ID: "a", Title: "a"}, {ID: "b", Title: "b"}}
	rememberSelection("Menu", "b")
	if item, _ := newChooser(Options{Title: "Menu", Items: items}).choices.Selected(); item.ID != "b" {
		t.Fatalf("reopened on %q", item.ID)
	}
	rememberSelection("Menu", "")
	if item, _ := newChooser(Options{Title: "Menu", Items: items}).choices.Selected(); item.ID != "a" {
		t.Fatalf("after Esc the menu opened on %q", item.ID)
	}
}

// A load that is done before loadingDelay draws nothing; one that takes longer draws the page and keeps it for
// loadingMinimum.
func TestOnlySlowWorkShowsTheLoadingPage(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	var drawn strings.Builder
	persistentScreen.Store(1)
	defer persistentScreen.Store(0)
	if err := Loading(context.Background(), "Machines", "Loading", reader, &drawn, func(context.Context) error { time.Sleep(loadingDelay / 3); return nil }); err != nil || drawn.Len() != 0 {
		t.Fatalf("quick work drew %q, err=%v", drawn.String(), err)
	}
	failed := errors.New("no")
	if err := Loading(context.Background(), "Machines", "Loading", reader, &drawn, func(context.Context) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("quick failure lost: %v", err)
	}
	start := time.Now()
	if err := Loading(context.Background(), "Machines", "Loading", reader, &drawn, func(context.Context) error { time.Sleep(loadingDelay + 20*time.Millisecond); return nil }); err != nil || !strings.Contains(drawn.String(), "Machines") {
		t.Fatalf("slow work drew %q, err=%v", drawn.String(), err)
	}
	if took := time.Since(start); took < loadingDelay+loadingMinimum {
		t.Fatalf("the loading page flashed: the whole load took %s", took)
	}
}

func TestLongLoadSaysWhatItWaitsFor(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	model := loadingModel{title: "Services", detail: "Loading services", width: 80, height: 24, shown: time.Now().Add(-7 * time.Second)}
	if view := ansi.Strip(model.render()); !strings.Contains(view, "Loading services · still waiting, 7 s") || !strings.Contains(view, "Esc") {
		t.Fatalf("a long load shows\n%s", view)
	}
}

// A link below the spinner is wrapped, never cut: it is opened on another device.
func TestLoadingShowsTheWholeLinkBelow(t *testing.T) {
	link := "https://console.example.test/login/team/" + strings.Repeat("a", 60)
	model := loadingModel{title: "Sign in to Acme", detail: "Waiting for your company sign-in\n\nThe page opens on any device:\n" + link, width: 48, height: 24, shown: time.Now().Add(-7 * time.Second)}
	view := ansi.Strip(model.render())
	if joined := strings.Join(strings.Fields(view), ""); !strings.Contains(joined, link) || !strings.Contains(view, "still waiting, 7 s") || strings.Count(view, "\n") != 23 {
		t.Fatalf("the waiting page shows\n%s", view)
	}
}

func TestFailedLoadSaysWhyAndTriesAgain(t *testing.T) {
	model := loadFailedModel{title: "Services", reason: "Paperboat cannot be reached.\nCheck your connection.", width: 80, height: 24}
	if view := ansi.Strip(model.render()); !strings.Contains(view, "Paperboat cannot be reached.") || !strings.Contains(view, "Enter try again") || strings.Count(view, "\n") != 23 {
		t.Fatalf("a failed load shows\n%s", view)
	}
	for press, again := range map[rune]bool{tea.KeyEnter: true, tea.KeyEscape: false} {
		next, command := model.Update(tea.KeyPressMsg{Code: press})
		if command == nil || next.(loadFailedModel).again != again {
			t.Errorf("key %v: again=%v", press, next.(loadFailedModel).again)
		}
	}
}

func TestHeaderFollowsTheHeight(t *testing.T) {
	t.Setenv("LC_ALL", "en_US.UTF-8")
	options := Options{Header: strings.Join(Boat, "\n"), ShortHeader: "Paperboat 1", Items: []Item{{ID: "a", Title: "A"}}}
	if tall := RenderFrame(options, 80, tallScreen); !strings.Contains(tall, Boat[0]) {
		t.Fatalf("a tall terminal shows no boat:\n%s", tall)
	}
	if usual := RenderFrame(options, 80, 24); !strings.Contains(usual, Boat[0]) {
		t.Fatalf("a menu that fits an 80x24 terminal shows no boat:\n%s", usual)
	}
	options.Items = slices.Repeat(options.Items, 20)
	if short := RenderFrame(options, 80, 24); strings.Contains(short, Boat[0]) || !strings.HasPrefix(short, "Paperboat 1") {
		t.Fatalf("a short terminal shows\n%s", short)
	}
	t.Setenv("LC_ALL", "C")
	if ascii := RenderFrame(options, 80, 40); !strings.HasPrefix(ascii, "Paperboat 1") {
		t.Fatalf("a terminal without UTF-8 shows\n%s", ascii)
	}
}

func TestEmptyMenuNamesNoRowKeys(t *testing.T) {
	model := newChooser(Options{Empty: "Nothing here yet.", Select: "open", Keys: []Key{{Key: "tab", Action: "actions", Desc: "actions", Row: true}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}})
	model.width, model.height = 80, 24
	if footer := model.footer(); strings.Contains(footer, "open") || strings.Contains(footer, "actions") || !strings.Contains(footer, "refresh") {
		t.Fatalf("footer of an empty menu: %s", footer)
	}
	if model, _ = press(t, model, tea.KeyPressMsg{Code: tea.KeyTab}); model.confirmed {
		t.Fatal("a key that needs a row left an empty menu")
	}
}

// Space ticks a row and keeps the menu; Enter goes on.
func TestSpaceTicksAndEnterGoesOn(t *testing.T) {
	ticked := false
	rows := func() []Item {
		return []Item{{ID: "console", Title: map[bool]string{true: "[x] Console", false: "[ ] Console"}[ticked], Ticks: true}}
	}
	model := newChooser(Options{Title: "Parts", Items: rows(), Cycle: func(string, int) []Item { ticked = !ticked; return rows() }})
	model.resize(80, 24)
	model, command := press(t, model, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if view := model.render(); command != nil || !strings.Contains(view, "[x] Console") {
		t.Fatalf("space did not tick:\n%s", view)
	}
	if _, command = press(t, model, tea.KeyPressMsg{Code: tea.KeyEnter}); command == nil {
		t.Fatal("Enter did not go on")
	}
}

func TestAProblemStandsUnderTheRowsUntilAKey(t *testing.T) {
	model := newChooser(Options{Title: "Where", Items: []Item{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}}, Problem: "The token does not work."})
	model.resize(80, 24)
	if !strings.Contains(model.render(), "The token does not work.") {
		t.Fatal(model.render())
	}
	if model, _ = press(t, model, tea.KeyPressMsg{Code: tea.KeyDown}); strings.Contains(model.render(), "The token") {
		t.Fatal("the problem stays")
	}
}
