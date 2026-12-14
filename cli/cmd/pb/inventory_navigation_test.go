package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
)

func TestInventoryContinuationPreservesInvocationAndFilters(t *testing.T) {
	root := newRootCommand()
	command, _, err := root.Find([]string{"tunnel", "route", "list"})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command.SetOut(&output)
	if err := writeInventoryContinuation(command, []string{"tun_1"}, "a cursor", 50); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if !strings.Contains(text, "pb tunnel route list tun_1 --cursor") || !strings.Contains(text, "--limit 50") {
		t.Fatalf("continuation=%q", text)
	}
}
func TestHomePreferenceIDsMatchActualRows(t *testing.T) {
	// preferences.HomeIDs is deleted; the live observable is Validate accepting the row's ID in
	// HomeOrder (the customizable direction). The stale-ID direction has no live enumeration.
	for _, item := range homeItems() {
		doc := preferences.Default()
		doc.TUI.HomeOrder = []string{item.ID}
		if err := preferences.Validate(doc); err != nil {
			t.Errorf("home row %s cannot be customized: %v", item.ID, err)
		}
	}
}
func TestPreviewListExposesPaginationAndFilters(t *testing.T) {
	command, _, err := newRootCommand().Find([]string{"preview", "list"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cursor", "limit", "q", "state", "owner"} {
		if command.Flags().Lookup(name) == nil {
			t.Errorf("missing %s", name)
		}
	}
}

func TestHomeSessionActionsRespectLifecycleAndSharing(t *testing.T) {
	for _, scenario := range []struct {
		state     string
		isDefault bool
		allowed   []string
	}{{"running", false, []string{"attach", "sharing", "rename", "close"}}, {"closed", false, []string{"rename", "delete"}}, {"closed", true, []string{"rename"}}} {
		actions := homeSessionActions(api.TerminalSession{State: scenario.state, IsDefault: scenario.isDefault})
		if len(actions) != len(scenario.allowed) {
			t.Fatalf("state=%s actions=%v", scenario.state, actions)
		}
		for i, action := range actions {
			if action.ID != scenario.allowed[i] {
				t.Errorf("state=%s action=%s want %s", scenario.state, action.ID, scenario.allowed[i])
			}
		}
	}
}

func TestInteractiveForegroundCommandsKeepTheirTerminal(t *testing.T) {
	for _, args := range [][]string{{"new"}, {"session"}, {"machine"}, {"environments"}, {"daemon"}, {"daemon", "run"}, {"send", "file.txt", "--to", "target"}, {"rsync", "source", "target:"}} {
		if !interactiveStreaming(args) {
			t.Errorf("foreground command captured: %v", args)
		}
	}
	for _, args := range [][]string{{"send", "list"}, {"session", "list"}} {
		if interactiveStreaming(args) {
			t.Errorf("finite command incorrectly streamed: %v", args)
		}
	}
}

func TestSelectedDiagnosticsProvideRecovery(t *testing.T) {
	for _, id := range []string{"setup", "identity", "credential", "inbox", "runtime", "workloads", "auth", "backend"} {
		detail := homeDoctorDetail(selector.Item{ID: id, Description: "current state"})
		if !strings.Contains(detail, "current state") || !strings.Contains(detail, "pb doctor --json") {
			t.Fatalf("missing detail/recovery for %s", id)
		}
	}
}
