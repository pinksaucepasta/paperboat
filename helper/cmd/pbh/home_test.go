package main

import (
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

func TestHomeSaysWhatRunsAndOffersOnlyWhatFits(t *testing.T) {
	installed := version
	t.Cleanup(func() { version = installed })
	version = "2026.12.02.1"
	ids := func(rows []selector.Item) (ids []string) {
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return ids
	}
	node := &homeView{parts: []partState{{"relay", true}, {"edge", false}}}
	if rows := node.rows(); !slices.Equal(ids(rows), []string{homeParts, homeUpdate, homeDoctor}) || rows[0].Description != "Not running: edge" || !strings.HasPrefix(rows[1].Description, "Checking") {
		t.Fatalf("a node without a settings file: %+v", rows)
	}
	file, err := settings.Parse("PAPERBOAT_PARTS=server\n")
	if err != nil {
		t.Fatal(err)
	}
	server := &homeView{server: true, backups: true, file: file, unapplied: true, latest: "2026.12.03.1", parts: []partState{{"server", true}, {"proxy", true}}}
	rows := server.rows()
	if !slices.Equal(ids(rows), []string{homeApply, homeParts, homeUpdate, homeDoctor, homeLink, homeRestore, homeSettings}) || rows[1].Description != "2 parts, all running" || rows[2].Description != "Version 2026.12.03.1 is out" {
		t.Fatalf("a server: %+v", rows)
	}
}

// The settings screen offers no install, names what stands only in the file without its value, and writes nothing that is discarded.
func TestSettingsScreenAppliesOnlyAChange(t *testing.T) {
	file, err := settings.Parse("PAPERBOAT_PARTS=server\nPAPERBOAT_DOMAIN=boat.example.com\nPAPERBOAT_OPERATOR_EMAIL=you@example.com\nPAPERBOAT_SENTRY_DSN=hidden\n")
	if err != nil {
		t.Fatal(err)
	}
	if others := otherSettings(file); !slices.Equal(others, []string{"PAPERBOAT_SENTRY_DSN"}) {
		t.Fatalf("others %q", others)
	}
	a := &answers{t: t, given: [][2]string{{"Settings", "email"}, {"What is your email address", "other@example.com"},
		{"Settings", homeApply}, {"Apply the changes?", "no"}, {"Settings", "ESC"}, {"What about your changes?", "drop"}}}
	ask := a.asker()
	choose, first := ask.choose, true
	ask.choose = func(title, about, selected string, rows []selector.Item) (string, error) {
		if title == "Settings" {
			offered := slices.ContainsFunc(rows, func(row selector.Item) bool { return row.ID == homeApply })
			if offered == first || slices.ContainsFunc(rows, func(row selector.Item) bool { return row.ID == setUpHere || row.ID == "domain" }) {
				t.Errorf("rows %+v", rows)
			}
			first = false
		}
		return choose(title, about, selected, rows)
	}
	for _, q := range questions { // answered, so that only the chosen one is asked
		if q.answered != nil && (q.here == nil || q.here(file)) && !q.answered(file) {
			a.given = append(a.given, [2]string{"", "ESC"})
		}
	}
	if err := ask.settingsMenu(t.Context(), t.TempDir(), file); err != nil {
		t.Fatal(err)
	}
}

func TestAClosedTerminalEndsTheHomeScreen(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	t.Cleanup(func() { os.Stdin = stdin; read.Close() })
	os.Stdin = read
	if _, err := write.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	if err := goOn(t.Context(), io.Discard); err != nil {
		t.Fatalf("Enter answered %v", err)
	}
	write.Close() // a closed terminal
	if err := goOn(t.Context(), io.Discard); !errors.Is(err, errLeft) {
		t.Fatalf("a closed terminal answered %v", err)
	}
}

func TestASettingsFileIsUnappliedUntilItsHashIsNoted(t *testing.T) {
	if !settingsUnapplied(t.TempDir(), "A=1\n") {
		t.Fatal("a file nobody applied counts as applied")
	}
}
