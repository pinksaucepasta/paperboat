//go:build darwin

package hostservice

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const covR3mac01ValidBaseline = `{"schema":"paperboat.power-baseline/v1","values":{"Battery Power":0,"AC Power":1}}`

func covR3mac01WriteBaselineFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatalf("write baseline fixture: %v", err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod baseline fixture to %04o: %v", perm, err)
	}
}

func TestCovR3Mac01CaptureBaselineKeepsExistingValidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	covR3mac01WriteBaselineFile(t, path, covR3mac01ValidBaseline, 0o600)

	applier := &platformApplier{baselinePath: path}
	if err := applier.captureBaseline(context.Background()); err != nil {
		t.Fatalf("captureBaseline with existing valid file: %v", err)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline after captureBaseline: %v", err)
	}
	if string(body) != covR3mac01ValidBaseline {
		t.Fatalf("existing baseline was overwritten: got %q, want %q", body, covR3mac01ValidBaseline)
	}
}

func TestCovR3Mac01CaptureBaselineRefusesUnsafeExistingFile(t *testing.T) {
	t.Run("wrong permissions", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "baseline.json")
		covR3mac01WriteBaselineFile(t, path, covR3mac01ValidBaseline, 0o644)

		applier := &platformApplier{baselinePath: path}
		if err := applier.captureBaseline(context.Background()); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("captureBaseline with 0644 baseline: err = %v, want ErrInvalidConfig", err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read baseline after refused captureBaseline: %v", err)
		}
		if string(body) != covR3mac01ValidBaseline {
			t.Fatalf("unsafe baseline was modified: got %q, want %q", body, covR3mac01ValidBaseline)
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "baseline.json")
		covR3mac01WriteBaselineFile(t, path, `{"schema":`, 0o600)

		applier := &platformApplier{baselinePath: path}
		if err := applier.captureBaseline(context.Background()); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("captureBaseline with malformed baseline: err = %v, want ErrInvalidConfig", err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read baseline after refused captureBaseline: %v", err)
		}
		if string(body) != `{"schema":` {
			t.Fatalf("malformed baseline was modified: got %q", body)
		}
	})
}

func TestCovR3Mac01LoadBaselineMissingFile(t *testing.T) {
	applier := &platformApplier{baselinePath: filepath.Join(t.TempDir(), "missing.json")}

	if _, err := applier.loadBaseline(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loadBaseline on missing file: err = %v, want os.ErrNotExist", err)
	}
}

func TestCovR3Mac01LoadBaselineValidRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	covR3mac01WriteBaselineFile(t, path, covR3mac01ValidBaseline, 0o600)

	applier := &platformApplier{baselinePath: path}
	baseline, err := applier.loadBaseline()
	if err != nil {
		t.Fatalf("loadBaseline on valid file: %v", err)
	}
	if baseline.Schema != "paperboat.power-baseline/v1" {
		t.Fatalf("schema = %q, want paperboat.power-baseline/v1", baseline.Schema)
	}
	want := map[string]int{"Battery Power": 0, "AC Power": 1}
	if !reflect.DeepEqual(baseline.Values, want) {
		t.Fatalf("values = %v, want %v", baseline.Values, want)
	}
}

func TestCovR3Mac01LoadBaselineRefusesUnsafeFiles(t *testing.T) {
	tests := []struct {
		name    string
		content string
		perm    os.FileMode
	}{
		{name: "wrong permissions", content: covR3mac01ValidBaseline, perm: 0o644},
		{name: "wrong schema", content: `{"schema":"paperboat.power-baseline/v2","values":{"Battery Power":1}}`, perm: 0o600},
		{name: "unknown field", content: `{"schema":"paperboat.power-baseline/v1","values":{"Battery Power":1},"extra":true}`, perm: 0o600},
		{name: "empty values", content: `{"schema":"paperboat.power-baseline/v1","values":{}}`, perm: 0o600},
		{name: "missing values", content: `{"schema":"paperboat.power-baseline/v1"}`, perm: 0o600},
		{name: "malformed JSON", content: `not json`, perm: 0o600},
		{name: "value outside 0 and 1", content: `{"schema":"paperboat.power-baseline/v1","values":{"AC Power":2}}`, perm: 0o600},
		{name: "unknown power source", content: `{"schema":"paperboat.power-baseline/v1","values":{"Solar Power":1}}`, perm: 0o600},
		{name: "trailing garbage", content: covR3mac01ValidBaseline + `garbage`, perm: 0o600},
		{name: "second value", content: covR3mac01ValidBaseline + covR3mac01ValidBaseline, perm: 0o600},
		{
			name:    "oversize file",
			content: `{"schema":"paperboat.power-baseline/v1","values":{"Battery Power":1,"` + strings.Repeat("A", 4100) + `":0}}`,
			perm:    0o600,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "baseline.json")
			covR3mac01WriteBaselineFile(t, path, test.content, test.perm)

			applier := &platformApplier{baselinePath: path}
			if _, err := applier.loadBaseline(); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("loadBaseline (%s): err = %v, want ErrInvalidConfig", test.name, err)
			}
		})
	}

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		path := filepath.Join(dir, "baseline.json")
		covR3mac01WriteBaselineFile(t, target, covR3mac01ValidBaseline, 0o600)
		if err := os.Symlink(target, path); err != nil {
			t.Fatalf("create symlink fixture: %v", err)
		}

		applier := &platformApplier{baselinePath: path}
		if _, err := applier.loadBaseline(); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("loadBaseline via symlink: err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "baseline.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("create directory fixture: %v", err)
		}

		applier := &platformApplier{baselinePath: path}
		if _, err := applier.loadBaseline(); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("loadBaseline on directory: err = %v, want ErrInvalidConfig", err)
		}
	})
}

func TestCovR3Mac01AllValues(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]int
		want   int
		got    bool
	}{
		{name: "nil map want 1", values: nil, want: 1, got: false},
		{name: "empty map want 0", values: map[string]int{}, want: 0, got: false},
		{name: "all 1 want 1", values: map[string]int{"Battery Power": 1, "AC Power": 1}, want: 1, got: true},
		{name: "all 1 want 0", values: map[string]int{"Battery Power": 1, "AC Power": 1}, want: 0, got: false},
		{name: "mixed want 1", values: map[string]int{"Battery Power": 1, "AC Power": 0}, want: 1, got: false},
		{name: "mixed want 0", values: map[string]int{"Battery Power": 1, "AC Power": 0}, want: 0, got: false},
		{name: "single 0 want 0", values: map[string]int{"Battery Power": 0}, want: 0, got: true},
		{name: "negative value want 1", values: map[string]int{"Battery Power": -1}, want: 1, got: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := allValues(test.values, test.want); got != test.got {
				t.Fatalf("allValues(%v, %d) = %v, want %v", test.values, test.want, got, test.got)
			}
		})
	}
}

// Restoring keep_awake's baseline is verified like keep_awake itself: `pmset -g custom` first, and on macOS 26 and
// later, which hide disablesleep there, the live SleepDisabled value.
func TestCovR3Mac01BaselineRestoredFallsBackToLive(t *testing.T) {
	liveCalls := 0
	live := func(value int, err error) func() (int, error) {
		return func() (int, error) { liveCalls++; return value, err }
	}
	want := map[string]int{"Battery Power": 1, "AC Power": 1}
	if !baselineRestored(want, map[string]int{"Battery Power": 1, "AC Power": 1}, live(0, errors.New("unused"))) || liveCalls != 0 {
		t.Fatalf("custom readout matching the baseline was not accepted on its own (live calls %d)", liveCalls)
	}
	// macOS 26: custom reports no disablesleep (read as 0) while the live state holds the restored 1.
	hidden := map[string]int{"Battery Power": 0, "AC Power": 0}
	if !baselineRestored(want, hidden, live(1, nil)) {
		t.Fatal("restored value visible only in the live state was refused")
	}
	if baselineRestored(want, hidden, live(0, nil)) {
		t.Fatal("live state that differs from the baseline was accepted")
	}
	if baselineRestored(want, hidden, live(0, ErrInvalidConfig)) {
		t.Fatal("unreadable live state was accepted")
	}
	// A mixed baseline cannot be confirmed by the single live value.
	if baselineRestored(map[string]int{"Battery Power": 0, "AC Power": 1}, hidden, live(1, nil)) {
		t.Fatal("mixed baseline was confirmed by one live value")
	}
}
