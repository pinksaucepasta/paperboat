package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
)

// No test reaches the real keychain or keyring of whoever runs it.
func init() {
	purgeCredentialStore = func() error { return nil }
	credentialStoreLocked = func() bool { return false }
}

func accountTestCommand(t *testing.T) *cobra.Command {
	t.Helper()
	command := &cobra.Command{Use: "uninstall"}
	command.SetContext(t.Context())
	command.Flags().String("config", "", "")
	command.Flags().String("state-root", "", "")
	command.Flags().StringArray(accountEnvironmentFlag, nil, "")
	return command
}

func accountTestHome(t *testing.T) string {
	t.Helper()
	home := uninstallIsolatePurgeHome(t)
	for _, name := range accountVariables {
		if !strings.HasPrefix(name, "XDG_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	return home
}

// Uninstall takes out exactly the servers pb wrote. A changed, foreign or linked one stays, and so does every other byte.
func TestUninstallTakesOnlyItsOwnServersOutOfAIAgents(t *testing.T) {
	home := accountTestHome(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const server = "https://api.example.test"
	wrote := mcpEntry{Command: "/usr/local/bin/pb", Args: []string{"mcp", "--read-only"}}
	edit := func(id, name, before string, entry mcpEntry) string {
		agent := mcpAgentByID(t, id)
		after, _, _, err := agent.edit([]byte(before), name, agent.entry(entry))
		if err != nil {
			t.Fatal(err)
		}
		return string(after)
	}
	file := func(body string, parts ...string) string {
		path := filepath.Join(append([]string{home}, parts...)...)
		uninstallWriteStateFile(t, path, body)
		return path
	}
	json := "// mine\n{\n  \"theme\": \"dark\", // keep\n  \"mcpServers\": {\n    \"other\": { \"command\": \"x\" } // mine\n  },\n}\n"
	toml := "# mine\nmodel = \"m\"\n\n[mcp_servers.other]\ncommand = \"x\" # mine\n"

	cursor := file(edit("cursor", "work", edit("cursor", "paperboat", json, wrote), mcpEntry{Command: self, Args: []string{"mcp"}}), ".cursor", "mcp.json")
	codex := file(edit("codex", "paperboat", toml, wrote), ".codex", "config.toml")
	hosted := file(edit("droid", "web", json, mcpEntry{URL: server + "/v1/mcp?readonly=1"}), ".factory", "mcp.json")
	changed := file(strings.Replace(json, `"other":`, `"paperboat": {"command": "/usr/local/bin/pb", "args": ["mcp"], "env": {"A": "b"}}, "other":`, 1), ".junie", "mcp", "mcp.json")
	otherProduct := file(edit("warp", "notes", edit("warp", "other-web", json, mcpEntry{URL: "https://else.example.test/v1/mcp"}), mcpEntry{Command: "/opt/pbx", Args: []string{"mcp"}}), ".warp", ".mcp.json")
	broken := file("{ not json", ".lmstudio", "mcp.json")
	keep := map[string]string{}
	for _, path := range []string{changed, otherProduct, broken} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		keep[path] = string(body)
	}
	linked := filepath.Join(home, ".kiro", "settings", "mcp.json")
	target := file(edit("kiro", "paperboat", json, wrote), "dotfiles", "kiro.json")
	if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linked); err == nil {
		keep[target] = edit("kiro", "paperboat", json, wrote)
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}

	notes := strings.Join(removeMCPEntries(server), "\n")
	for path, want := range map[string]string{cursor: json, codex: toml, hosted: json} {
		if body, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(body)) != strings.TrimSpace(want) {
			t.Errorf("%s = %q (%v), want the person's own settings as they were", path, body, err)
		}
	}
	for path, want := range keep {
		if body, err := os.ReadFile(path); err != nil || string(body) != want {
			t.Errorf("%s was changed: %q (%v)", path, body, err)
		}
	}
	named := []string{changed, broken}
	if keep[target] != "" {
		named = append(named, linked)
	}
	for _, path := range named {
		if !strings.Contains(notes, path) {
			t.Errorf("%s stays but is not named:\n%s", path, notes)
		}
	}
	if strings.Contains(notes, otherProduct) || strings.Count(notes, "\n")+1 != len(named) {
		t.Errorf("notes name more than what stays of Paperboat:\n%s", notes)
	}
}

// Every variable that moves an agent's settings is handed to the elevated re-run.
func TestAccountVariablesCoverEveryAgent(t *testing.T) {
	source, err := os.ReadFile("mcp_install.go")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?:mcpUnder|Getenv)\("(\w+)"`).FindAllStringSubmatch(string(source), -1)
	if len(found) < 5 {
		t.Fatalf("found only %v", found)
	}
	for _, match := range found {
		if !slices.Contains(accountVariables, match[1]) {
			t.Errorf("%s moves an agent's settings but uninstall does not pass it on", match[1])
		}
	}
}

// A root uninstall's account step and a reset empty the keychain or keyring; a locked or silent one is named, not waited for.
func TestSavedSignInsGoOrAreNamed(t *testing.T) {
	accountTestHome(t)
	seams := uninstallInstallCredSeams(t, nil, false)
	if done := cleanOwnAccount(accountTestCommand(t)); seams.purgeCalls != 1 || len(done.Notes) != 0 {
		t.Fatalf("purges %d, notes %q", seams.purgeCalls, done.Notes)
	}
	uninstallInstallCredSeams(t, nil, true)
	if done := cleanOwnAccount(accountTestCommand(t)); !slices.Equal(done.Notes, []string{signInsLocked}) {
		t.Fatalf("locked: %q", done.Notes)
	}
	uninstallInstallCredSeams(t, errors.New("refused"), false)
	if done := cleanOwnAccount(accountTestCommand(t)); len(done.Notes) != 1 || !strings.Contains(done.Notes[0], "refused") {
		t.Fatalf("failed: %q", done.Notes)
	}
	limit := signInRemovalLimit
	release := make(chan struct{})
	t.Cleanup(func() { close(release); signInRemovalLimit = limit })
	signInRemovalLimit = 10 * time.Millisecond
	purgeCredentialStore = func() error { <-release; return nil }
	if note, err := removeSavedSignIns(false); err != nil || note != signInsNoAnswer {
		t.Fatalf("silent: %q %v", note, err)
	}
	// A profile whose sign-in is not in a file, and no desktop session to reach the keyring.
	directory, err := config.DefaultCredentialDir()
	if err != nil {
		t.Fatal(err)
	}
	uninstallWriteStateFile(t, filepath.Join(directory, "profiles", "x.json"), "{}")
	if got := signInsOutOfReach(accountTestCommand(t)); got != (runtime.GOOS == "linux") {
		t.Fatalf("out of reach = %v", got)
	}
	if note, err := removeSavedSignIns(true); err != nil || note != signInsNoSession {
		t.Fatalf("out of reach: %q %v", note, err)
	}
}

func TestResetRemovesSavedSignIns(t *testing.T) {
	accountTestHome(t)
	seams := uninstallInstallCredSeams(t, nil, true)
	command := freshEnrollmentResetCommand()
	command.SetContext(withInstallDependencies(noServer(t, t.Context()), func(d *installDependencies) {
		d.rememberReplaced = func() (string, error) { return "", nil }
		d.freshCleanup = func(*cobra.Command) error {
			if seams.purgeCalls != 0 {
				t.Error("the sign-in went before the reset was done")
			}
			return nil
		}
	}))
	var output strings.Builder
	command.SetOut(&output)
	command.SetArgs([]string{"--yes"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if seams.purgeCalls != 1 || !strings.Contains(output.String(), signInsLocked) {
		t.Fatalf("purges %d, output %q", seams.purgeCalls, output.String())
	}
}

// auth.profile_dir is a folder a person chose: only Paperboat's names go, and the rest is reported.
func TestAccountStepCleansACustomProfileFolder(t *testing.T) {
	home := accountTestHome(t)
	folder := filepath.Join(home, "my-secrets")
	path, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.ProfileDir = folder
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(folder, "secrets", "profile-x.secret")
	mine := filepath.Join(folder, "aws.key")
	uninstallWriteStateFile(t, own, "x")
	uninstallWriteStateFile(t, mine, "kept")
	done := cleanOwnAccount(accountTestCommand(t))
	uninstallAssertPurgeAbsent(t, own)
	uninstallAssertPurgeFile(t, mine, "kept")
	if !slices.Contains(done.Left, mine) || len(done.Notes) != 0 {
		t.Fatalf("report = %+v", done)
	}
}

// sudo drops XDG_CONFIG_HOME: the login user's pb hands it over and the step cleans there. Without it the person is told.
func TestRootUninstallCleansTheFoldersTheLoginUserReallyUses(t *testing.T) {
	home := accountTestHome(t)
	custom := filepath.Join(home, "elsewhere")
	t.Setenv("XDG_CONFIG_HOME", custom)
	t.Setenv("CODEX_HOME", "relative")
	given := accountTestCommand(t)
	if err := given.ParseFlags(append(accountEnvironmentArgs(), "--"+accountEnvironmentFlag+"=LD_PRELOAD=/tmp/x.so")); err != nil {
		t.Fatal(err)
	}
	environment, known := accountEnvironment(given)
	if !known || !slices.Contains(environment, "XDG_CONFIG_HOME="+custom) ||
		slices.ContainsFunc(environment, func(v string) bool { return strings.HasPrefix(v, "LD_PRELOAD") || strings.HasPrefix(v, "CODEX_HOME") }) {
		t.Fatalf("environment %q, known %v", environment, known)
	}

	previous := runAccountStep
	t.Cleanup(func() { runAccountStep = previous })
	runAccountStep = func(*cobra.Command) ([]byte, bool, error) {
		return []byte("a warning\n{\"left\":[\"/x\"]}\n"), true, nil
	}
	if done := cleanAccount(given); len(done.Notes) != 0 || !slices.Equal(done.Left, []string{"/x"}) {
		t.Fatalf("with the folders known: %+v", done)
	}
	if done := cleanAccount(accountTestCommand(t)); runtime.GOOS != "windows" && !slices.Equal(done.Notes, []string{accountEnvironmentUnknown}) {
		t.Fatalf("with the folders unknown: %+v", done)
	}

	if runtime.GOOS == "windows" {
		return // the cleanup helper removes these folders
	}
	own, err := userpaths.Config("menu.json")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" && !strings.HasPrefix(own, custom) {
		t.Fatalf("%s is not in XDG_CONFIG_HOME", own)
	}
	uninstallWriteStateFile(t, own, "{}")
	cleanOwnAccount(accountTestCommand(t))
	uninstallAssertPurgeAbsent(t, own)
}
