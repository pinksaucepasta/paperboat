package service

import (
	"errors"
	"strings"
	"testing"
)

// TestCovR2ProdSafeInstanceTable pins the instance-suffix validator behind the unit/label names
// New builds: 1-64 chars of [A-Za-z0-9_-] only.
func TestCovR2ProdSafeInstanceTable(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"system", true},
		{"a", true},
		{"A", true},
		{"0", true},
		{"-", true},
		{"_", true},
		{"a-1_B", true},
		{strings.Repeat("a", 64), true},
		{"", false},
		{strings.Repeat("a", 65), false},
		{"bad/name", false},
		{"a b", false},
		{"a.b", false},
		{"../escape", false},
		{`a\b`, false},
		{"a:b", false},
		{"a\nb", false},
		{"é", false},
		{"aé", false},
		{" system", false},
		{"system ", false},
	} {
		if got := safeInstance(tc.value); got != tc.want {
			t.Errorf("safeInstance(%q)=%v, want %v", tc.value, got, tc.want)
		}
	}
}

// TestCovR2ProdSafeInstanceViaNewRefusesUnsafeAndBuildsPath pins that New refuses an unsafe
// instance on linux and darwin (ErrInvalidDefinition, no installer) and builds the suffixed
// unit/plist path for a safe one.
func TestCovR2ProdSafeInstanceViaNewRefusesUnsafeAndBuildsPath(t *testing.T) {
	exe := executable(t)
	root := t.TempDir()
	newWith := func(platform, instance string) (*Installer, error) {
		return New(Config{
			Platform:    platform,
			Kind:        WorkerKind,
			Instance:    instance,
			ConfigRoot:  root,
			Executable:  exe,
			User:        "test",
			Group:       "test",
			Arguments:   []string{"run"},
			Environment: map[string]string{"HOME": "/home/test"},
			Controller:  &controller{},
		})
	}

	for _, tc := range []struct {
		platform, instance, wantPathPart string
	}{
		{"linux", "system", "-system.service"},
		{"linux", "a-1_B", "-a-1_B.service"},
		{"darwin", "system", ".system.plist"},
		{"darwin", "a-1_B", ".a-1_B.plist"},
	} {
		installer, err := newWith(tc.platform, tc.instance)
		if err != nil {
			t.Fatalf("%s instance %q refused: %v", tc.platform, tc.instance, err)
		}
		if installer == nil || !strings.Contains(installer.DefinitionPath(), tc.wantPathPart) {
			t.Fatalf("%s instance %q: definition path %q lacks %q", tc.platform, tc.instance, installer.DefinitionPath(), tc.wantPathPart)
		}
	}

	for _, platform := range []string{"linux", "darwin"} {
		for _, instance := range []string{"bad/name", "a b", "a.b", strings.Repeat("a", 65), "é", "../escape"} {
			installer, err := newWith(platform, instance)
			if installer != nil || !errors.Is(err, ErrInvalidDefinition) {
				t.Errorf("%s instance %q: installer=%v err=%v, want nil + ErrInvalidDefinition", platform, instance, installer, err)
			}
		}
	}
}
