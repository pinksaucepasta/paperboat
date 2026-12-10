package systemenv

import (
	"context"
	"strings"
	"testing"
)

// DefaultEnvironment expands %-specifiers (systemd-system.conf(5)): a literal % is written %%.
func TestSystemdValuesEscapePercent(t *testing.T) {
	e := testEnv(t, "linux", nil)
	if got := e.Render(File{Kind: KindSystemd}, map[string]string{"A": "50% off %h"}); !strings.Contains(got, `"A=50%% off %%h"`) {
		t.Fatalf("systemd %q", got)
	}
}

// Names WOW64 and logon synthesize are Windows' own; elsewhere they are ordinary.
func TestWindowsReservesSynthesizedNames(t *testing.T) {
	values := map[string]string{"PROCESSOR_ARCHITEW6432": "x", "HomeDrive": "x", "HOMEPATH": "x", "API_KEY": "1"}
	if got := (Env{GOOS: "windows"}).Filter(values); len(got) != 1 || got["API_KEY"] != "1" {
		t.Fatalf("windows kept %v", got)
	}
	if got := (Env{GOOS: "linux"}).Filter(values); len(got) != 4 {
		t.Fatalf("linux dropped names: %v", got)
	}
}

type matchingManager struct {
	fakeManager
	matching []map[string][]string
}

func (m *matchingManager) UnsetMatching(_ context.Context, hashes map[string][]string) error {
	m.matching = append(m.matching, hashes)
	return nil
}

// A manager that can compare gets the hash of each value we set, so a value an administrator changed since stays.
func TestRemoveHandsOurValuesToAComparingManager(t *testing.T) {
	e := testEnv(t, "linux", nil)
	m := &matchingManager{}
	if _, err := e.Install(map[string]string{"A": "1", "B": "2"}, m); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Install(map[string]string{"A": "1"}, m); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if len(m.matching) != 2 || strings.Join(m.matching[0]["B"], ",") != valueHash("2") || len(m.matching[0]) != 1 || strings.Join(m.matching[1]["A"], ",") != valueHash("1") || len(m.matching[1]) != 1 || len(m.unset) != 0 {
		t.Fatalf("matching unsets %v, plain unsets %v", m.matching, m.unset)
	}
}
