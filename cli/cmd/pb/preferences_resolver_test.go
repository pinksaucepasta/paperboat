package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
	"github.com/spf13/cobra"
)

func preferenceTestRoot() *cobra.Command {
	root := &cobra.Command{Use: "pb"}
	root.PersistentFlags().String("config", "", "")
	root.PersistentFlags().String("server", "", "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().Bool("no-customization", false, "")
	preview := &cobra.Command{Use: "preview [port]", Run: func(*cobra.Command, []string) {}}
	preview.Flags().Bool("background", false, "")
	tunnel := &cobra.Command{Use: "tunnel"}
	create := &cobra.Command{Use: "create [name]", Run: func(*cobra.Command, []string) {}}
	create.Flags().String("port", "", "")
	create.Flags().BoolP("wait", "w", false, "")
	tunnel.AddCommand(create)
	ssh := &cobra.Command{Use: "ssh machine", Aliases: []string{"connect-ssh"}, Run: func(*cobra.Command, []string) {}}
	for _, name := range []string{"scp", "sftp", "rsync"} {
		root.AddCommand(&cobra.Command{Use: name + " args", DisableFlagParsing: true, Run: func(*cobra.Command, []string) {}})
	}
	config := &cobra.Command{Use: "config"}
	config.AddCommand(&cobra.Command{Use: "customize", Run: func(*cobra.Command, []string) {}})
	root.AddCommand(preview, tunnel, ssh, config)
	return root
}

func TestRawToolShortcutOptionAritiesAndGlobalFlags(t *testing.T) {
	root := preferenceTestRoot()
	doc := preferences.Default()
	doc.Shortcuts = map[string]preferences.Shortcut{
		"upload":  {Command: []string{"scp"}, Args: []string{"{args}", "{1}", "mac:{2}"}},
		"sync":    {Command: []string{"rsync"}, Args: []string{"{args}", "{1}", "mac:{2}"}},
		"rawsftp": {Command: []string{"sftp"}, Args: []string{"{args}", "mac"}},
	}
	got, _, err := resolvePreferences(root, doc, []string{"upload", "-P", "2222", "local file", "remote path"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"scp", "-P", "2222", "local file", "mac:remote path"}) {
		t.Fatalf("scp expansion=%q", got)
	}
	got, _, err = resolvePreferences(root, doc, []string{"sync", "--exclude", "*.tmp", "-avz", "local/", "remote/"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"rsync", "--exclude", "*.tmp", "-avz", "local/", "mac:remote/"}) {
		t.Fatalf("rsync expansion=%q", got)
	}
	if _, _, err = resolvePreferences(root, doc, []string{"sync", "--unknown-option", "value", "local", "remote"}); err == nil {
		t.Fatal("ambiguous raw option accepted for indexed shortcut")
	}
	got, _, err = resolvePreferences(root, doc, []string{"rawsftp", "--vendor-option", "value"})
	if err != nil || !reflect.DeepEqual(got, []string{"sftp", "--vendor-option", "value", "mac"}) {
		t.Fatalf("raw passthrough=%q err=%v", got, err)
	}

	got, err = normalizeRawGlobalFlags(root, []string{"--server=before.example", "scp", "-P2222", "local", "mac:remote", "--json", "--config", "custom.json", "--", "--server", "external"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"scp", "-P2222", "local", "mac:remote", "--", "--server", "external"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("raw globals=%q want=%q", got, want)
	}
	if value, _ := root.PersistentFlags().GetString("config"); value != "custom.json" {
		t.Fatalf("config=%q", value)
	}
	if value, _ := root.PersistentFlags().GetString("server"); value != "before.example" {
		t.Fatalf("server=%q", value)
	}
	if value, _ := root.PersistentFlags().GetBool("json"); !value {
		t.Fatal("json flag was not applied")
	}
	if _, err := normalizeRawGlobalFlags(preferenceTestRoot(), []string{"scp", "local", "mac:path", "--config"}); err == nil {
		t.Fatal("missing global flag value accepted")
	}
}

func TestPreferenceShortcutExpansionIsArgvOnlyAndPreservesDash(t *testing.T) {
	root := preferenceTestRoot()
	doc := preferences.Default()
	doc.Shortcuts = map[string]preferences.Shortcut{"mac": {Command: []string{"ssh"}, Args: []string{"mac", "{args}"}}, "copy": {Command: []string{"ssh"}, Args: []string{"{args}", "{2}@{1}"}}}
	if err := validatePreferencesCommands(root, doc); err != nil {
		t.Fatal(err)
	}
	got, _, err := resolvePreferences(root, doc, []string{"mac", ";rm -rf /", "--", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ssh", "mac", ";rm -rf /", "--", "--json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%q want=%q", got, want)
	}
	got, _, err = resolvePreferences(root, doc, []string{"copy", "host", "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"ssh", "user@host"}) {
		t.Fatalf("embedded template=%q", got)
	}
}

func TestPreferencePortActionAndCanonicalCollision(t *testing.T) {
	root := preferenceTestRoot()
	doc := preferences.Default()
	doc.PortAction = "tunnel"
	got, _, err := resolvePreferences(root, doc, []string{"3000"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"tunnel", "create", "--port", "3000"}) {
		t.Fatalf("port=%q", got)
	}
	doc.Shortcuts = map[string]preferences.Shortcut{"ssh": {Command: []string{"preview"}}}
	if err := validatePreferencesCommands(root, doc); err == nil {
		t.Fatal("canonical collision accepted")
	}
}

func TestPreferenceDefaultsRespectExplicitFlagsAndRejectSensitiveFlags(t *testing.T) {
	root := preferenceTestRoot()
	doc := preferences.Default()
	doc.Defaults = map[string]map[string]string{"tunnel create": {"wait": "true"}}
	if err := validatePreferencesCommands(root, doc); err != nil {
		t.Fatal(err)
	}
	got, explain, err := resolvePreferences(root, doc, []string{"tunnel", "create", "demo", "--wait=false"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"tunnel", "create", "demo", "--wait=false"}) || len(explain.Defaults) != 0 {
		t.Fatalf("explicit flag overwritten: %q %+v", got, explain)
	}
	got, _, err = resolvePreferences(root, doc, []string{"tunnel", "create", "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1] != "--wait=true" {
		t.Fatalf("default missing: %q", got)
	}
	doc.Defaults = map[string]map[string]string{"preview": {"json": "true"}}
	if err := validatePreferencesCommands(root, doc); err == nil || !strings.Contains(err.Error(), "cannot be configured") {
		t.Fatalf("sensitive default err=%v", err)
	}
	doc.Defaults = map[string]map[string]string{"tunnel create": {"wait": "not-bool"}}
	if err := validatePreferencesCommands(root, doc); err == nil {
		t.Fatal("invalid typed default accepted")
	}
}

func TestPreferenceRootFlagsAndOperandAccounting(t *testing.T) {
	root := preferenceTestRoot()
	doc := preferences.Default()
	doc.Shortcuts = map[string]preferences.Shortcut{"pick": {Command: []string{"ssh"}, Args: []string{"{args}", "{2}@{1}"}}}
	got, _, err := resolvePreferences(root, doc, []string{"--json", "pick", "host", "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"--json", "ssh", "user@host"}) {
		t.Fatalf("root flags/templates=%q", got)
	}
	doc.Shortcuts["literal"] = preferences.Shortcut{Command: []string{"ssh"}, Args: []string{"{1}"}}
	doc.Shortcuts["literal-rest"] = preferences.Shortcut{Command: []string{"ssh"}, Args: []string{"{1}", "{args}"}}
	for _, test := range []struct {
		name string
		args []string
		want []string
	}{
		{"rest first", []string{"pick", "--", "host", "user"}, []string{"ssh", "--", "user@host"}},
		{"indexed only", []string{"literal", "--", "-host"}, []string{"ssh", "--", "-host"}},
		{"rest last", []string{"literal-rest", "--", "-host", "echo"}, []string{"ssh", "--", "-host", "echo"}},
		{"empty boundary", []string{"literal", "host", "--"}, []string{"ssh", "host", "--"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := resolvePreferences(root, doc, test.args)
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("literal indexed operands=%q want=%q err=%v", got, test.want, err)
			}
		})
	}
	doc.Shortcuts["boat"] = preferences.Shortcut{Command: []string{"tunnel", "create"}, Args: []string{"{args}", "{1}"}}
	doc.Defaults = map[string]map[string]string{"tunnel create": {"wait": "true"}}
	got, _, err = resolvePreferences(root, doc, []string{"boat", "--", "-demo"})
	if err != nil || !reflect.DeepEqual(got, []string{"tunnel", "create", "--wait=true", "--", "-demo"}) {
		t.Fatalf("default crossed literal boundary: %q err=%v", got, err)
	}
	doc.Shortcuts = map[string]preferences.Shortcut{"one": {Command: []string{"ssh"}, Args: []string{"{1}"}}}
	if _, _, err := resolvePreferences(root, doc, []string{"one"}); err == nil {
		t.Fatal("missing operand accepted")
	}
	if _, _, err := resolvePreferences(root, doc, []string{"one", "host", "extra"}); err == nil {
		t.Fatal("discarded operand accepted")
	}
}

func TestPreparePreferencesBypassDoesNotReadInvalidPreferences(t *testing.T) {
	root := preferenceTestRoot()
	configPath := filepath.Join(t.TempDir(), "config.json")
	path, err := preferences.Path(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"bogus":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, invocation := range [][]string{{"login", "--no-browser"}, {"auth", "login", "--no-browser"}} {
		args := append([]string{"--config", configPath}, invocation...)
		if got, _, err := preparePreferences(newRootCommand(), args, context.Background()); err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("sign-in recovery args=%q got=%q err=%v", args, got, err)
		}
	}
	for _, args := range [][]string{{"--config", "/no/such/parent/config.json", "--no-customization", "preview", "3000"}, {"--config", "/no/such/parent/config.json", "config", "customize"}} {
		got, ctx, err := preparePreferences(root, args, context.Background())
		if err != nil {
			t.Fatalf("args=%q err=%v", args, err)
		}
		if !reflect.DeepEqual(got, args) || preferences.FromContext(ctx).Version != 1 {
			t.Fatalf("bypass got=%q", got)
		}
	}
	for _, args := range [][]string{{"--config", "/no/such/parent/config.json", "--help"}, {"--config", "/no/such/parent/config.json", "help", "config"}, {"--config", "/no/such/parent/config.json", "--version"}} {
		if got, _, err := preparePreferences(root, args, context.Background()); err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("recovery args=%q got=%q err=%v", args, got, err)
		}
	}
}

func TestPreferenceGlobalSelectionUsesLastOccurrenceBeforeDash(t *testing.T) {
	root := preferenceTestRoot()
	args := []string{"--config", "first.json", "--config=second.json", "--no-customization", "--no-customization=false", "preview", "3000", "--", "--config=remote.json", "--no-customization"}
	if got := preferenceFlagValue(root, args, "config"); got != "second.json" {
		t.Fatalf("config=%q", got)
	}
	if preferenceFlag(args, "no-customization") {
		t.Fatal("last pre-boundary false did not win")
	}
}

// F21-159: a preferences file from a newer version blocks the commands that read preferences with an error that
// names the way out, and the way out works (--no-customization, `pb config customize`, sign-in, help, version);
// the file itself is never rewritten.
func TestNewerPreferencesVersionNamesTheRecoveryAndRecoveryWorks(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	path, err := preferences.Path(configPath)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"version":2,"port_action":"preview"}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = preparePreferences(preferenceTestRoot(), []string{"--config", configPath, "preview", "3000"}, context.Background())
	var invalid *preferences.InvalidError
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "pb config customize") || !strings.Contains(err.Error(), "--no-customization") {
		t.Fatalf("a newer preferences version: err=%v, want the recovery named", err)
	}
	for _, invocation := range [][]string{{"--no-customization", "preview", "3000"}, {"config", "customize"}, {"login", "--no-browser"}, {"--version"}, {"--help"}} {
		args := append([]string{"--config", configPath}, invocation...)
		if _, _, err := preparePreferences(preferenceTestRoot(), args, context.Background()); err != nil {
			t.Fatalf("recovery %q: %v", invocation, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, body) {
		t.Fatal("a refused load rewrote the preferences file")
	}
}

// 2026-12-17, a Mac: a preferences file pb could not load made `pb install` (and every command) refuse with a
// message that named neither the file nor why. Commands that set up or remove pb now run without it, after one line
// that names the file; other commands still refuse, naming the file and the reason.
// Mutation that fails it: preferenceSetupInvocation returning false, or preferenceLoadFailure without its path.
func TestSetupCommandsRunOverPreferencesTheyCannotLoadAndRefusalsNameTheFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	invalid := func(t *testing.T) (string, string) {
		configPath := filepath.Join(t.TempDir(), "config.json")
		path, _ := preferences.Path(configPath)
		if err := os.WriteFile(path, []byte(`{"version":1,`), 0o600); err != nil {
			t.Fatal(err)
		}
		return configPath, path
	}
	unreadable := func(t *testing.T) (string, string) {
		parent := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(parent, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		configPath := filepath.Join(parent, "config.json")
		path, _ := preferences.Path(configPath)
		return configPath, path
	}
	for name, tc := range map[string]struct {
		file func(*testing.T) (string, string)
		why  string
	}{"invalid": {invalid, "are invalid"}, "unreadable": {unreadable, "could not be read"}} {
		t.Run(name, func(t *testing.T) {
			configPath, path := tc.file(t)
			want := "Local command preferences in " + path + " " + tc.why
			// A wrong operand count is each command's own refusal, before it runs: the file named once, in the warning
			// (a preferences refusal would name it again), proves preferences did not block. daemon and __* are what
			// pair, login and uninstall start.
			for _, command := range [][]string{{"install", "extra"}, {"uninstall", "extra"}, {"reset", "extra"}, {"setup", "extra"},
				{"update", "extra"}, {"daemon", "extra"}, {"__userdir"}} {
				var stdout, stderr bytes.Buffer
				code := run(context.Background(), append([]string{"--config", configPath}, command...), &stdout, &stderr)
				if code == 0 || strings.Count(stderr.String(), path) != 1 || !strings.Contains(stderr.String(), want+".") ||
					!strings.Contains(stderr.String(), "continues without them") {
					t.Fatalf("pb %s over %s preferences: code %d\n%s", command, name, code, stderr.String())
				}
			}
			var stdout, stderr bytes.Buffer
			if code := run(context.Background(), []string{"--config", configPath, "preview", "3000"}, &stdout, &stderr); code == 0 ||
				!strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "continues without them") {
				t.Fatalf("pb preview over %s preferences: code %d\n%s", name, code, stderr.String())
			}
		})
	}
}
