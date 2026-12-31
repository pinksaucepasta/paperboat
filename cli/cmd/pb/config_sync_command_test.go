package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"

	"github.com/adrg/xdg"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/spf13/cobra"
)

type configSyncSourceFixture struct {
	repos  []api.ConfigRepository
	grants map[string]configsync.RepositoryReadAccess
	calls  []string
}

func (f *configSyncSourceFixture) ListConfigRepositories(context.Context) ([]api.ConfigRepository, error) {
	return f.repos, nil
}
func (f *configSyncSourceFixture) ConfigRepositoryReadAccess(_ context.Context, id, url string) (configsync.RepositoryReadAccess, error) {
	f.calls = append(f.calls, id)
	a, ok := f.grants[id]
	if !ok {
		return a, errors.New("not registered")
	}
	if url != "" && a.CloneURL != url {
		return a, errors.New("endpoint unauthorized")
	}
	return a, nil
}
func configSyncSourceBare(t *testing.T, source string) string {
	t.Helper()
	path := filepath.Join(shorttemp.Dir(t), "remote.git")
	repo, err := git.PlainInit(path, true)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(value interface {
		Encode(plumbing.EncodedObject) error
	}) plumbing.Hash {
		encoded := repo.Storer.NewEncodedObject()
		if err := value.Encode(encoded); err != nil {
			t.Fatal(err)
		}
		hash, err := repo.Storer.SetEncodedObject(encoded)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	tree := &object.Tree{}
	if source != "" {
		blob := repo.Storer.NewEncodedObject()
		blob.SetType(plumbing.BlobObject)
		writer, _ := blob.Writer()
		writer.Write([]byte(source))
		writer.Close()
		hash, err := repo.Storer.SetEncodedObject(blob)
		if err != nil {
			t.Fatal(err)
		}
		nested := encode(&object.Tree{Entries: []object.TreeEntry{{Name: filepath.Base(configsync.SharedSourceConfigPath), Mode: filemode.Regular, Hash: hash}}})
		tree.Entries = []object.TreeEntry{{Name: ".paperboat", Mode: filemode.Dir, Hash: nested}}
	}
	treeHash := encode(tree)
	signature := object.Signature{Name: "test", Email: "test@invalid", When: time.Now()}
	hash := encode(&object.Commit{Author: signature, Committer: signature, Message: "source", TreeHash: treeHash})
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), hash)); err != nil {
		t.Fatal(err)
	}
	repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main")))
	return path
}
func configSyncSourceBackendFixture(t *testing.T, sources map[string]string) *configSyncSourceFixture {
	t.Helper()
	f := &configSyncSourceFixture{grants: map[string]configsync.RepositoryReadAccess{}}
	for id, source := range sources {
		url := configSyncSourceBare(t, source)
		f.repos = append(f.repos, api.ConfigRepository{ID: id, DisplayName: id, ExternalRef: url, Provider: "git"})
		f.grants[id] = configsync.RepositoryReadAccess{RepositoryID: id, CloneURL: url, Branch: "main", Transport: "local", Capability: "repository_contents_read", ExpiresAt: time.Now().Add(5 * time.Minute)}
	}
	return f
}
func TestConfigSyncSourceInitNoOverwriteOrLinkedParent(t *testing.T) {
	root := shorttemp.Dir(t)
	path := filepath.Join(root, "new", "config-sync.jsonc")
	if err := initMachineConfigSource(path); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "// Paperboat config sync\n" {
		t.Fatal("unexpected initialized source")
	}
	if err := initMachineConfigSource(path); err == nil || !errors.Is(err, os.ErrExist) || !errors.Is(err, errUsage) {
		t.Fatalf("existing source refusal lost its expected classification: %v", err)
	} else if strings.Contains(err.Error(), path) {
		t.Fatalf("existing source path leaked in refusal: %q", err.Error())
	}
	other := shorttemp.Dir(t)
	link := filepath.Join(root, "link")
	if err := os.Symlink(other, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	recoveryPath := filepath.Join(link, "source.json")
	if err := initMachineConfigSource(recoveryPath); err == nil || strings.Contains(err.Error(), link) {
		t.Fatalf("linked parent accepted or leaked its path: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0700); err != nil {
		t.Fatal(err)
	}
	shorttemp.OwnByUser(t, link) // as the user's own unelevated token would create it
	if err := initMachineConfigSource(recoveryPath); err != nil {
		t.Fatalf("source initialization did not recover after repairing its parent: %v", err)
	}
	if data, err := os.ReadFile(recoveryPath); err != nil || string(data) != "// Paperboat config sync\n" {
		t.Fatalf("recovered source was not initialized: %q %v", data, err)
	}
}
func TestConfigSyncSourceProjectionActualFilesOnlyAndMachineOverride(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"one": `{"automatic_updates": true, "paths": {"editor": {"local_path": "~/editor.json", "kind": "file"}}}`})
	machine, err := configsync.ParseSourceConfig([]byte(`{"paths": {"editor": {"local_path": "~/local.json"}}}`), configsync.DefaultSourceConfigLimits())
	if err != nil {
		t.Fatal(err)
	}
	home := shorttemp.Dir(t)
	projection, err := buildConfigSyncProjection(context.Background(), backend, machine, "one", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", home, false)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := configsync.ParseSourceConfig([]byte(`{"automatic_updates": true, "paths": {"editor": {"local_path": "~/editor.json", "kind": "file"}}}`), configsync.DefaultSourceConfigLimits())
	effective, _ := configsync.MergeSourceConfigs(shared, machine, "")
	if projection.Revision != effective.Revision || projection.PullRepositoryID != "one" || projection.PushRepositoryID != "one" || len(projection.PathRules) != 1 || projection.PathRules[0].LocalPath != "~/local.json" || !projection.AutomaticUpdates {
		t.Fatalf("bad projection %+v", projection)
	}
	if projection.SharedRevision == "" {
		t.Fatal("observed commit omitted")
	}
}
func TestConfigSyncSourceRedirectPrimaryBoundedAndBranchStrict(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"one": `{"pull": {"repository": "two"}}`, "two": `{"pull": {"repository": "two"}}`})
	projection, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "one", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	if err != nil || projection.PullRepositoryID != "two" {
		t.Fatal("author-selected primary not followed", err)
	}
	backend = configSyncSourceBackendFixture(t, map[string]string{"one": `{"pull": {"repository": "two"}}`, "two": `{"pull": {"repository": "one"}}`})
	if _, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "one", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false); err == nil || !strings.Contains(err.Error(), "repeatedly") {
		t.Fatal("primary loop accepted", err)
	}
	backend = configSyncSourceBackendFixture(t, map[string]string{"one": ""})
	machine, _ := configsync.ParseSourceConfig([]byte(`{"pull": {"repository": "one", "branch": "other"}}`), configsync.DefaultSourceConfigLimits())
	if _, err := buildConfigSyncProjection(context.Background(), backend, machine, "", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false); err == nil {
		t.Fatal("unauthorized branch accepted")
	}
}
func TestConfigSyncSourceNoOpDisabledAndConfirmationFencing(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"one": "", "two": ""})
	one, two := "one", "two"
	current := api.ConfigAssignment{PullRepositoryID: &one, PushRepositoryID: &two}
	projection, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "", current, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	if err != nil || len(projection.PathRules) != 0 || projection.PullRepositoryID != "one" || projection.PushRepositoryID != "two" {
		t.Fatal("empty file projection/current distinct target", err)
	}
	scope := configSyncProjectionConfirmationScope("machine", 2, projection)
	for _, mutation := range []func(*configSyncProjection){func(p *configSyncProjection) { p.SharedRevision = "other" }, func(p *configSyncProjection) { p.Revision = "other" }, func(p *configSyncProjection) { p.PushRepositoryID = "other" }} {
		copy := projection
		mutation(&copy)
		if scope == configSyncProjectionConfirmationScope("machine", 2, copy) {
			t.Fatal("stale projection scope accepted")
		}
	}
	if scope == configSyncProjectionConfirmationScope("other-machine", 2, projection) || scope == configSyncProjectionConfirmationScope("machine", 3, projection) {
		t.Fatal("stale machine/version scope accepted")
	}
}

func TestConfigSyncSourceCommandRequiresYesAndRecordsConsent(t *testing.T) {
	root := shorttemp.Dir(t)
	state := testRuntimeRoot(t, filepath.Join(root, "state"))
	t.Setenv("HOME", root)
	previous := xdg.ConfigHome
	xdg.ConfigHome = filepath.Join(root, "xdg")
	t.Cleanup(func() { xdg.ConfigHome = previous })
	bare := configSyncSourceBare(t, `{"paths": {"editor": {"local_path": "~/editor.json", "kind": "file"}}}`)
	mutations, consents, started := 0, 0, 0
	version := int64(0)
	var submitted map[string]any
	syncsFrom := "" // the repository that runs already
	ruleName, ruleURL := "Source", ""
	team := "" // the team whose GitHub connection reads the repository, and whose policy gives it to the machine
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("account read missing authentication")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/config-repositories":
			writeAPIData(t, w, map[string]any{"items": []map[string]any{{"id": "repo", "display_name": "Source", "provider": "git", "external_ref": bare, "team_id": team}}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 1, "next_offset": nil}})
		case "POST /v1/config-repositories/repo/read-access":
			writeAPIData(t, w, configsync.RepositoryReadAccess{RepositoryID: "repo", CloneURL: bare, Branch: "main", Transport: "local", Capability: "repository_contents_read", ExpiresAt: time.Now().Add(5 * time.Minute)})
		case "GET /v1/machines/machine/config-rule":
			if team != "" {
				writeAPIData(t, w, map[string]any{"matched": true, "team_id": team, "target": "machine:*", "repository": ruleName, "repository_url": ruleURL, "repository_id": "repo", "branch": "main", "state": "connected", "allow_other_repository": true, "read_only": true})
				return
			}
			writeAPIData(t, w, map[string]any{"matched": false, "state": "none", "allow_other_repository": true})
		case "GET /v1/machines/machine/config-assignment":
			if syncsFrom != "" {
				writeAPIData(t, w, map[string]any{"id": "assignment", "version": version, "consent_state": "accepted", "source": "machine", "pull_repository_id": syncsFrom})
				return
			}
			writeAPIData(t, w, map[string]any{"version": version})
		case "PUT /v1/machines/machine/config-assignment":
			mutations++
			if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
				t.Error(err)
			}
			if submitted["expected_version"] != float64(version) {
				t.Error("wrong optimistic version")
			}
			writeAPIData(t, w, map[string]any{"id": "assignment", "version": version + 1, "consent_state": "pending"})
		case "GET /v1/machines":
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{{ID: "machine", Alias: "machine", Platform: "linux"}}, "pagination": api.Pagination{Limit: 200, Total: 1}})
		case "GET /v1/machines/machine/config-assignment/warning":
			facts := map[string]any{"revision": "warning-exact", "text": "Anyone who can open Source can read the synced files, old versions included."}
			if syncsFrom != "" {
				facts["syncs_from"] = map[string]any{"repository_id": syncsFrom, "name": "me/dotfiles", "branch": "main"}
			}
			writeAPIData(t, w, facts)
		case "POST /v1/machines/machine/config-assignment/consent":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["warning_revision"] != "warning-exact" || body["expected_version"] != float64(version+1) {
				t.Error("wrong consent fencing")
			}
			consents++
			writeAPIData(t, w, map[string]any{"id": "assignment", "version": version + 2, "consent_state": "accepted"})
		default:
			t.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, srv.URL)
	store, err := identity.Open(identity.Config{StateRoot: state})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRegistration(identity.Registration{ServerURL: srv.URL, MachineID: "machine", EnvironmentID: "environment", PublicKeyID: store.Current().ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(store.Current().Public()), InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	path, err := configsync.DefaultMachineSourcePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := initMachineConfigSource(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	run := func(operation string, extra ...string) (string, error) {
		command := newRootCommand()
		command.SetContext(context.Background())
		leaf, _, err := command.Find([]string{"config", "sync", operation})
		if err != nil {
			t.Fatal(err)
		}
		if operation == "apply" {
			leaf.RunE = func(cmd *cobra.Command, args []string) error {
				return runConfigSyncSourceCommandWithService(cmd, args, true, func(_ context.Context, id string, install bool) error {
					if id != "machine" || !install {
						t.Error("wrong local service action")
					}
					started++
					return nil
				})
			}
		}
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetErr(&output)
		args := append([]string{"--config", configPath, "config", "sync", operation}, extra...)
		command.SetArgs(args)
		err = command.Execute()
		return output.String(), err
	}
	execute := func(operation string, extra ...string) (string, error) {
		return run(operation, append([]string{"--repository", "Source"}, extra...)...)
	}
	output, err := execute("apply", "--json")
	if err == nil || mutations != 0 {
		t.Fatalf("apply without --yes mutated: %v %s", err, output)
	}
	if !strings.Contains(output, `"code":"confirmation_required"`) || !strings.Contains(output, "Anyone who can open Source can read the synced files, old versions included. Apply configuration revision ") || strings.Contains(output, "confirmation_token") || strings.Contains(output, `"data"`) {
		t.Fatalf("apply without --yes did not report one confirmation error: %s", output)
	}
	if output, err = execute("apply", "--yes", "--json"); err != nil {
		t.Fatalf("apply failed %v %s", err, output)
	}
	if mutations != 1 || consents != 1 || started != 1 {
		t.Fatalf("missing configure/consent/service: %d %d %d", mutations, consents, started)
	}
	shared, _ := configsync.ParseSourceConfig([]byte(`{"paths": {"editor": {"local_path": "~/editor.json", "kind": "file"}}}`), configsync.DefaultSourceConfigLimits())
	effective, _ := configsync.MergeSourceConfigs(shared, configsync.SourceConfig{}, "")
	if submitted["configuration_revision"] != effective.Revision {
		t.Fatal("API configuration revision differs from actual files")
	}
	rules, ok := submitted["path_rules"].([]any)
	if !ok || len(rules) != 1 || rules[0].(map[string]any)["source"] != "shared" {
		t.Fatal("rule provenance omitted")
	}
	if _, err := execute("apply", "--json"); err == nil || mutations != 1 {
		t.Fatal("apply ran again without --yes")
	}
	// Replacing what runs is named; applying the same repository again replaces nothing.
	for from, named := range map[string]bool{"other": true, "repo": false} {
		syncsFrom = from
		output, err := execute("apply", "--json")
		if err == nil || mutations != 1 || strings.Contains(output, "machine now syncs from me/dotfiles. It will sync from Source instead. Files already on it stay until the new repository changes them. Anyone who can open Source") != named {
			t.Fatalf("replacing %s: %v %s", from, err, output)
		}
	}
	syncsFrom = ""
	// By its name only.
	for _, other := range []string{"repo", "#repo", bare} {
		if output, err := run("validate", "--json", "--repository", other); err == nil {
			t.Errorf("--repository %s was taken: %s", other, output)
		}
	}
	output, err = execute("validate", "--json")
	if err != nil || !strings.Contains(output, `"schema_version":"1.0"`) || strings.Contains(output, `"password"`) {
		t.Fatalf("unsafe JSON validation: %v %s", err, output)
	}

	// A repository the team's connection reads is only pulled, by the rule or by name and whatever the machine's file says,
	// and the worker reads the same revision from the same files; otherwise it pauses at once.
	team = "acme"
	for _, file := range []string{"{}", `{"mode": "bidirectional"}`} {
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		machine, err := configsync.LoadSourceConfig(path, configsync.DefaultSourceConfigLimits())
		if err != nil {
			t.Fatal(err)
		}
		worker, err := configsync.MergeAssignedConfigs(shared, machine, "", root, false, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, extra := range [][]string{{"--yes", "--json"}, {"--yes", "--json", "--repository", "Source"}} {
			if output, err := run("apply", extra...); err != nil {
				t.Errorf("%s %v: %v %s", file, extra, err, output)
			}
			if submitted["mode"] != "pull_only" || submitted["configuration_revision"] != worker.Revision {
				t.Errorf("%s %v: applied mode %v revision %v, the worker reads %s", file, extra, submitted["mode"], submitted["configuration_revision"], worker.Revision)
			}
		}
	}

	// What the team calls the repository and what it is called here are both said when they differ.
	ruleName, ruleURL = "servers", bare
	if output, err := run("validate"); err != nil || !strings.Contains(output, `The repository team acme calls "servers" is connected as "Source" in your account.`) {
		t.Errorf("another name in the account: %v %s", err, output)
	}
	// It can only be read, so a file that pushes to it is refused with that reason.
	for file, says := range map[string]string{
		`{"mode": "push_only", "push": {"repository": "Source"}}`: "The repository Source can only be read here: it belongs to team acme.",
		"{\n  \"mod\": \"pull_only\"\n}":                          `line 2, column 3: unknown key "mod". Did you mean "mode"?`,
	} {
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := run("validate"); err == nil || !strings.Contains(output+commandFailureMessage(err, classifyCommandFailure(err)), says) {
			t.Errorf("%s: %v %s", file, err, output)
		}
	}
}

// A team's repository is only read: under "push" it is refused beside a repository of your own, before anything is applied.
func TestConfigSyncRefusesATeamRepositoryUnderPush(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"mine": `{}`, "teams": `{}`})
	for i := range backend.repos {
		if backend.repos[i].ID == "teams" {
			backend.repos[i].TeamID = "acme"
		}
	}
	project := func(pull, push string) error {
		machine, err := configsync.ParseSourceConfig(fmt.Appendf(nil, `{"mode": "bidirectional", "pull": {"repository": %q}, "push": {"repository": %q}}`, pull, push), configsync.DefaultSourceConfigLimits())
		if err != nil {
			t.Fatal(err)
		}
		_, err = buildConfigSyncProjection(context.Background(), backend, machine, "", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
		return err
	}
	if err := project("mine", "teams"); err == nil || !strings.Contains(commandFailureMessage(err, classifyCommandFailure(err)), "The repository teams can only be read here: it belongs to team acme.") {
		t.Errorf("a team repository under push: %v", err)
	}
	if err := project("mine", "mine"); err != nil {
		t.Errorf("a repository of your own: %v", err)
	}
}

func TestConfigSyncSourcePushOnlyIgnoresInheritedPull(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{
		"bootstrap":   `{"mode": "push_only", "pull": {"repository": "inactive-pull"}, "push": {"repository": "active-push"}}`,
		"active-push": `{"mode": "push_only", "pull": {"repository": "inactive-pull"}, "push": {"repository": "active-push"}}`,
	})
	projection, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "bootstrap", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	if err != nil || projection.PullRepositoryID != "" || projection.PushRepositoryID != "active-push" {
		t.Fatalf("push-only primary used inactive pull: projection=%+v error=%v", projection, err)
	}
	for _, id := range backend.calls {
		if id == "inactive-pull" {
			t.Fatal("inactive inherited pull was authorized or fetched")
		}
	}
	machine, _ := configsync.ParseSourceConfig([]byte(`{"mode": "push_only", "pull": {"repository": "inactive-pull"}, "push": {"repository": "active-push"}}`), configsync.DefaultSourceConfigLimits())
	if _, err := buildConfigSyncProjection(context.Background(), backend, machine, "", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false); err != nil {
		t.Fatal("inactive machine pull selected for bootstrap", err)
	}
}

func TestConfigSyncSourcePathInitJSON(t *testing.T) {
	root := shorttemp.Dir(t)
	previous := xdg.ConfigHome
	xdg.ConfigHome = root
	t.Cleanup(func() { xdg.ConfigHome = previous })
	t.Setenv(localtestroot.EnvName, root) // the machine source lives in statedir.ConfigDir()
	for _, operation := range []string{"path", "init"} {
		command := newRootCommand()
		command.SetContext(context.Background())
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetErr(&output)
		command.SetArgs([]string{"config", "sync", operation, "--json"})
		if err := command.Execute(); err != nil {
			t.Fatalf("%s JSON failed: %v %s", operation, err, output.String())
		}
		var envelope struct {
			OK            bool              `json:"ok"`
			SchemaVersion string            `json:"schema_version"`
			Data          map[string]string `json:"data"`
		}
		if err := json.Unmarshal(output.Bytes(), &envelope); err != nil || !envelope.OK || envelope.SchemaVersion != "1.0" || envelope.Data["path"] == "" {
			t.Fatalf("%s did not return safe path envelope: %v %s", operation, err, output.String())
		}
	}
}

func TestConfigAssignmentAbsenceRequiresPureHTTPStatusCause(t *testing.T) {
	for _, fixture := range []struct {
		name string
		body string
		want bool
	}{
		{name: "valid not found response", body: `{"error":{"code":"not_found","message":"resource absent"}}`, want: true},
		{name: "malformed not found response", body: `{"error":`, want: false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(fixture.body))
			}))
			defer server.Close()
			client := api.New(server.URL, config.Credential{}, server.Client())
			_, err := client.ConfigAssignment(context.Background(), "machine_01")
			if err == nil || !api.IsNotFound(err) {
				t.Fatalf("fixture did not produce API not-found: %v", err)
			}
			if got := configAssignmentMissingOnly(err); got != fixture.want {
				t.Fatalf("absence proof=%v, want %v", got, fixture.want)
			}
			if fixture.want && configAssignmentMissingOnly(errors.Join(err, syscall.EIO)) {
				t.Fatal("joined operational sibling was hidden as an absent assignment")
			}
		})
	}
}

// An empty repository or a missing branch used to surface only as the generic
// "could not finish the command" message.
func TestConfigSyncProjectionExplainsEmptyRepositoryAndMissingBranch(t *testing.T) {
	t.Setenv("PATH", "")
	empty := filepath.Join(shorttemp.Dir(t), "empty.git")
	if _, err := git.PlainInit(empty, true); err != nil {
		t.Fatal(err)
	}
	backend := configSyncSourceBackendFixture(t, map[string]string{"branch": ""})
	backend.repos = append(backend.repos, api.ConfigRepository{ID: "empty", DisplayName: "empty", ExternalRef: empty, Provider: "git"})
	backend.grants["empty"] = configsync.RepositoryReadAccess{RepositoryID: "empty", CloneURL: empty, Branch: "main", Transport: "local", Capability: "repository_contents_read", ExpiresAt: time.Now().Add(5 * time.Minute)}
	missing := backend.grants["branch"]
	missing.Branch = "trunk"
	backend.grants["branch"] = missing
	for repository, want := range map[string]string{"empty": "no commits", "branch": "does not have the sync branch"} {
		_, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, repository, api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
		failure := classifyCommandFailure(err)
		if err == nil || failure.kind != commandRejected || !strings.Contains(commandFailureMessage(err, failure), want) {
			t.Fatalf("%s: kind=%v message=%q err=%v", repository, failure.kind, commandFailureMessage(err, failure), err)
		}
	}
}

// F11-02 device finding: with an empty machine file and no assignment, validate
// ended in the generic failure text because the missing selection was an
// unclassified error.
func TestConfigSyncProjectionWithoutARepositoryExplainsTheChoice(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"one": ""})
	_, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if err == nil || !strings.Contains(message, "--repository") || !strings.Contains(message, "pb config sync path") || strings.Contains(message, "could not finish") {
		t.Fatalf("message=%q err=%v", message, err)
	}
}

// A local repository is registered with the path it has on the machine that created it. Another
// machine of the account must be told it cannot reach it, not that Paperboat "could not finish".
func TestConfigSyncValidateNamesARepositoryThisMachineCannotReach(t *testing.T) {
	backend := configSyncSourceBackendFixture(t, map[string]string{"elsewhere": ""})
	if err := os.RemoveAll(backend.repos[0].ExternalRef); err != nil {
		t.Fatal(err)
	}
	_, err := buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "elsewhere", api.ConfigAssignment{}, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	var rejection commandRejection
	if !errors.As(err, &rejection) || rejection.reason != commandRejectConfigRepositoryUnavailable {
		t.Fatalf("error = %v, want the unreachable-repository refusal", err)
	}
	if message := rejection.Error(); !strings.Contains(message, "cannot reach the config repository") || strings.Contains(message, backend.repos[0].ExternalRef) {
		t.Fatalf("refusal = %q, want a message without the other machine's path", message)
	}
}

// After the team removes a repository the machine keeps a revoked assignment naming it;
// apply read shared config from it and the server refused read access with 404, so every
// `pb config sync apply` on that machine failed (a test VM). Only the file decides now.
func TestConfigSyncSourceIgnoresARevokedAssignmentsRepositories(t *testing.T) {
	t.Setenv("PATH", "")
	backend := configSyncSourceBackendFixture(t, map[string]string{"one": ""})
	team := "team-repository"
	current := api.ConfigAssignment{ID: "cfgteam", Version: 4, ConsentState: "revoked", PullRepositoryID: &team, Mode: "pull_only"}
	machine, _ := configsync.ParseSourceConfig([]byte(`{"pull": {"repository": "one"}}`), configsync.DefaultSourceConfigLimits())
	projection, err := buildConfigSyncProjection(context.Background(), backend, machine, "", current, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if projection.PullRepositoryID != "one" || projection.PushRepositoryID == team {
		t.Fatalf("projection uses the revoked repository: %+v", projection)
	}
	for _, call := range backend.calls {
		if call == team {
			t.Fatal("read access asked for the revoked assignment's repository")
		}
	}
	_, err = buildConfigSyncProjection(context.Background(), backend, configsync.SourceConfig{}, "", current, configSyncMachineNames{}, shorttemp.Dir(t), "", shorttemp.Dir(t), false)
	if err == nil || !strings.Contains(err.Error(), "No repository is selected") {
		t.Fatal("an empty file after a revoked assignment must ask for a repository:", err)
	}
	for _, call := range backend.calls {
		if call == team {
			t.Fatal("read access asked for the revoked assignment's repository")
		}
	}
}

func TestConfigSyncPathRuleRefusalNamesTheRuleAndTheFix(t *testing.T) {
	err := configSyncPathRuleRefusal(&configsync.PathRuleError{RuleID: "machine:cfg/a.txt", Code: "unsupported_destination"})
	var usage usageError
	if !errors.As(err, &usage) || !usage.refusal || !strings.Contains(usage.publicMessage, "machine:cfg/a.txt") || !strings.Contains(usage.publicMessage, "[os.windows]") {
		t.Fatalf("refusal = %#v", err)
	}
	other := errors.New("not a path rule")
	if configSyncPathRuleRefusal(other) != other {
		t.Fatal("an unrelated error was rewritten")
	}
}
