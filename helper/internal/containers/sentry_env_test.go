package containers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

var reportingOff = []string{"--env", "PAPERBOAT_SENTRY_ENABLED=false"}

func TestSentryEnvironmentPassesTheDSNFilePathNeverTheDSN(t *testing.T) {
	dir := t.TempDir()
	// Without a DSN of the owner's they report to their server, and to nobody once that is switched off.
	server := []string{"--env", "PAPERBOAT_SENTRY_ENABLED=true", "--env", "PAPERBOAT_SENTRY_RELEASE=2026.11.18.1", "--env", "PAPERBOAT_SENTRY_ENVIRONMENT=production"}
	for off, want := range map[bool][]string{true: reportingOff, false: server} {
		if _, err := WriteReportsOff(dir, off); err != nil {
			t.Fatal(err)
		}
		if args, err := sentryEnvironment(dir, "2026.11.18.1", ""); err != nil || !slices.Equal(args, want) {
			t.Fatalf("no file, off %v: %v %v", off, args, err)
		}
	}
	if _, err := WriteReportsOff(dir, true); err != nil { // a tracker of the owner's own wins
		t.Fatal(err)
	}
	path := filepath.Join(dir, SentryDSNFile)
	const dsn = "https://publickey@example.invalid/1"
	if err := os.WriteFile(path, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := sentryEnvironment(dir, "2026.11.18.1", "")
	want := []string{"--env", "PAPERBOAT_SENTRY_ENABLED=true", "--env", "PAPERBOAT_SENTRY_DSN_FILE=" + path, "--env", "PAPERBOAT_SENTRY_RELEASE=2026.11.18.1", "--env", "PAPERBOAT_SENTRY_ENVIRONMENT=production"}
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("args=%v err=%v", args, err)
	}
	if strings.Contains(strings.Join(args, " "), "publickey") {
		t.Fatal("the DSN reached the docker command line")
	}
}

func TestSentryEnvironmentRefusesUnsafeFiles(t *testing.T) {
	for name, prepare := range map[string]func(path string) error{
		"group readable": func(path string) error { return os.WriteFile(path, []byte("x"), 0o640) },
		"oversized":      func(path string) error { return os.WriteFile(path, make([]byte, maxSentryDSNBytes+1), 0o600) },
		"symlink": func(path string) error {
			target := filepath.Join(filepath.Dir(path), "target")
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				return err
			}
			return os.Symlink(target, path)
		},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, SentryDSNFile)
		if err := prepare(path); err != nil {
			t.Fatal(err)
		}
		if args, err := sentryEnvironment(dir, "2026.11.18.1", ""); !slices.Equal(args, reportingOff) || err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
}

// A release the reporting library would refuse turns reporting off with a reason instead of crash-looping the container.
func TestSentryEnvironmentWithAnUnusableReleaseTurnsReportingOff(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SentryDSNFile), []byte("https://publickey@example.invalid/1"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, release := range []string{"", "has space", strings.Repeat("a", 129)} {
		if args, err := sentryEnvironment(dir, release, ""); !slices.Equal(args, reportingOff) || err == nil {
			t.Fatalf("release %q: args=%v err=%v", release, args, err)
		}
	}
}

func TestSentryEnvironmentPassesTheNodeIDOnlyWhenValid(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SentryDSNFile), []byte("https://publickey@example.invalid/1"), 0o600); err != nil {
		t.Fatal(err)
	}
	const node = "node_01234567-89ab-4def-8123-456789abcdef"
	args, err := sentryEnvironment(dir, "2026.11.18.1", node)
	if err != nil || !slices.Contains(args, "PAPERBOAT_SENTRY_NODE="+node) {
		t.Fatalf("args=%v err=%v", args, err)
	}
	for _, bad := range []string{"", "node_x", "someone@example.com"} {
		args, err := sentryEnvironment(dir, "2026.11.18.1", bad)
		if err != nil || strings.Contains(strings.Join(args, " "), "PAPERBOAT_SENTRY_NODE") {
			t.Fatalf("node %q: args=%v err=%v", bad, args, err)
		}
	}
}

func TestCapabilityNodeIDReadsTheGeneratedRuntimeArguments(t *testing.T) {
	dir := t.TempDir()
	if id := capabilityNodeID(dir, "relay"); id != "" {
		t.Fatalf("missing runtime args gave %q", id)
	}
	const node = "node_01234567-89ab-4def-8123-456789abcdef"
	if err := os.MkdirAll(filepath.Join(dir, "relay"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "relay", "runtime.args"), []byte(`["-listen",":1","-node-id","`+node+`"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if id := capabilityNodeID(dir, "relay"); id != node {
		t.Fatalf("id=%q", id)
	}
}

// Both the relay and the edge ("tunnel") containers get the DSN file, the switch and the environment label.
func TestSentryEnvironmentLabelsRelayAndEdgeContainers(t *testing.T) {
	for name, tc := range map[string]struct {
		file  *string
		label string
	}{
		"absent":   {nil, "production"},
		"canary":   {ptr("canary\n"), "canary"},
		"invalid":  {ptr("Canary Prod!"), "production"},
		"empty":    {ptr(""), "production"},
		"too long": {ptr(strings.Repeat("a", 100)), "production"},
		"33 chars": {ptr(strings.Repeat("a", 33)), "production"},
	} {
		dir := t.TempDir()
		dsnPath := filepath.Join(dir, SentryDSNFile)
		if err := os.WriteFile(dsnPath, []byte("https://publickey@example.invalid/1"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.file != nil {
			if err := os.WriteFile(filepath.Join(dir, SentryEnvironmentFile), []byte(*tc.file), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, capability := range []string{"relay", "tunnel"} {
			args, err := sentryEnvironment(dir, "2026.11.18.1", capabilityNodeID(dir, capability))
			if err != nil {
				t.Fatalf("%s %s: %v", name, capability, err)
			}
			for _, want := range []string{"PAPERBOAT_SENTRY_ENABLED=true", "PAPERBOAT_SENTRY_DSN_FILE=" + dsnPath, "PAPERBOAT_SENTRY_ENVIRONMENT=" + tc.label} {
				if !slices.Contains(args, want) {
					t.Fatalf("%s %s: %q missing from %v", name, capability, want, args)
				}
			}
		}
	}
}

func TestSentryEnvironmentLabelIgnoresASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("canary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, SentryEnvironmentFile)); err != nil {
		t.Fatal(err)
	}
	if got := sentryEnvironmentLabel(dir); got != "production" {
		t.Fatalf("label=%q", got)
	}
}

func ptr(s string) *string { return &s }

// pbh hands a managed global node's name to its containers, the node_name tag of their events.
func TestSentryEnvironmentPassesAGlobalNodesName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SentryDSNFile), []byte("https://publickey@example.invalid/1"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := sentryEnvironment(dir, "2026.11.18.1", "")
	if err != nil || strings.Contains(strings.Join(args, " "), reporting.NodeNameEnv) {
		t.Fatalf("no installation: args=%v err=%v", args, err)
	}
	state := `{"version":1,"config":{"endpoint_host":"europe-helsinki-1.example.test"},"claim":{"scope_type":"global"}}`
	if err := os.WriteFile(filepath.Join(dir, "selfhost.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err = sentryEnvironment(dir, "2026.11.18.1", "")
	if err != nil || !slices.Contains(args, reporting.NodeNameEnv+"=europe-helsinki-1") {
		t.Fatalf("args=%v err=%v", args, err)
	}
}

// A container reads the DSN when it starts, so a running one with another DSN is not kept.
func TestAnotherSentryDSNReplacesTheRunningContainer(t *testing.T) {
	dir := t.TempDir()
	specs := map[string]bool{}
	for _, project := range []string{"1", "2"} {
		if err := os.WriteFile(filepath.Join(dir, SentryDSNFile), []byte("https://publickey@example.invalid/"+project), 0o600); err != nil {
			t.Fatal(err)
		}
		spec, err := (&Launcher{StateDir: dir, Release: "2026.11.18.1"}).runtimeSpec(t.Context(), "relay", "example.test/relay:1")
		if err != nil {
			t.Fatal(err)
		}
		specs[spec] = true
	}
	if len(specs) != 2 {
		t.Fatal("a changed DSN keeps the running container")
	}
}
