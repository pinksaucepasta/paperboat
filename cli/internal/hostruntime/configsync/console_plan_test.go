package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
)

func canonicalDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func consolePlan(t *testing.T, path, shared string, mode AssignmentMode) (wire.Plan, error) {
	t.Helper()
	return PlanForConsole(context.Background(), path, canonicalDir(t), canonicalDir(t), canonicalDir(t), wire.PlanRequest{
		MachineName: "laptop", RepositoryID: "cfgrepo_1", RepositoryName: "me/dotfiles", CloneURL: "https://git.example.test/me/dotfiles.git", Branch: "main", Transport: "https",
		Mode: mode, SharedConfig: &wire.SharedFile{Revision: "head", Content: shared},
	})
}

func machineSource(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(canonicalDir(t), "config-sync.jsonc")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// The plan is what the sync worker computes from the same files afterwards; otherwise it pauses at once.
func TestPlanForConsoleMatchesWhatTheWorkerReads(t *testing.T) {
	const shared = `{"paths": {"shell/zshrc": {"local_path": "~/.zshrc", "kind": "file"}}}`
	for name, tc := range map[string]struct {
		file string
		mode AssignmentMode
		want AssignmentMode
		keep string // text of the file that has to survive
	}{
		"no file":              {"", "", ModeBidirectional, ""},
		"no file, a direction": {"", ModePullOnly, ModePullOnly, ""},
		"only comments":        {"// mine\n", ModePushOnly, ModePushOnly, "// mine"},
		"the files decide":     {`{"mode": "pull_only"}`, "", ModePullOnly, ""},
		"named in the file":    {`{"pull": {"repository": "me/dotfiles"}}`, "", ModeBidirectional, ""},
		"another direction":    {"{\n  // why\n  \"mode\": \"pull_only\", // here\n  \"automatic_updates\": true,\n}\n", ModeBidirectional, ModeBidirectional, "// why"},
	} {
		path := machineSource(t, tc.file)
		plan, err := consolePlan(t, path, shared, tc.mode)
		if err != nil || plan.Mode != tc.want || len(plan.PathRules) != 1 {
			t.Errorf("%s: %+v, %v", name, plan, err)
			continue
		}
		machine, err := LoadSourceConfig(path, DefaultSourceConfigLimits())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		source, err := ParseSourceConfig([]byte(shared), DefaultSourceConfigLimits())
		if err != nil {
			t.Fatal(err)
		}
		if effective, err := MergeSourceConfigs(source, machine, "laptop"); err != nil || effective.Revision != plan.Revision {
			t.Errorf("%s: the worker reads revision %s, planned %s (%v)", name, effective.Revision, plan.Revision, err)
		}
		if data, _ := os.ReadFile(path); !strings.Contains(string(data), tc.keep) || strings.Contains(tc.file, "automatic_updates") && !plan.AutomaticUpdates {
			t.Errorf("%s: file is now %s", name, data)
		}
	}
}

func TestPlanForConsoleRefusesAndLeavesTheFile(t *testing.T) {
	for name, tc := range map[string]struct{ file, shared, says string }{
		"another repository in the file":   {`{"pull": {"repository": "other"}}`, `{}`, "name another repository"},
		"a short name others may have too": {`{"pull": {"repository": "dotfiles"}}`, `{}`, `the whole name "me/dotfiles"`},
		"a key twice":                      {`{"mode": "pull_only", "mode": "pull_only"}`, `{}`, "This machine's config-sync.jsonc"},
		"a path too long":                  {`{"paths": {"` + strings.Repeat("a", 125) + `": {"local_path": "~/a", "kind": "file"}}}`, `{}`, "too long"},
		"a broken file":                    {`{"mode": 3}`, `{}`, "This machine's config-sync.jsonc"},
		"a broken shared file":             {`{}`, `{"nope": 1}`, "The repository's"},
	} {
		path := machineSource(t, tc.file)
		_, err := consolePlan(t, path, tc.shared, ModePushOnly)
		var refused *PlanRefusal
		if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.says) {
			t.Errorf("%s: %v", name, err)
		}
		if data, _ := os.ReadFile(path); string(data) != tc.file {
			t.Errorf("%s: the file was changed to %s", name, data)
		}
	}
}

// A team's repository is only read, so asking to push to it is refused and the file stays.
func TestPlanForConsoleNeverPushesToATeamsRepository(t *testing.T) {
	path := machineSource(t, `{"mode": "pull_only"}`)
	plan := func(mode AssignmentMode) error {
		_, err := PlanForConsole(context.Background(), path, canonicalDir(t), canonicalDir(t), canonicalDir(t), wire.PlanRequest{
			MachineName: "laptop", RepositoryID: "cfgrepo_1", RepositoryName: "acme/config", CloneURL: "https://git.example.test/acme/config.git", Branch: "main", Transport: "https",
			Mode: mode, ReadOnly: true, SharedConfig: &wire.SharedFile{Revision: "head", Content: `{}`},
		})
		return err
	}
	var refused *PlanRefusal
	if err := plan(ModePushOnly); !errors.As(err, &refused) || !strings.Contains(refused.Message, "only be read") {
		t.Errorf("push: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"mode": "pull_only"}` {
		t.Errorf("the file was changed to %s", data)
	}
	if err := plan(ModePullOnly); err != nil {
		t.Errorf("pull: %v", err)
	}
}

// What a team's policy starts is written without anybody looking at it first: the machine's file and the repository cannot
// turn it into another direction, and neither may name a place outside the home folder. The worker asks the same again.
func TestTeamPolicyPlanOnlyPullsIntoTheHomeFolder(t *testing.T) {
	home := canonicalDir(t)
	quoted, err := json.Marshal(filepath.Join(canonicalDir(t), "hosts")) // as this system writes it: C:\hosts on Windows
	if err != nil {
		t.Fatal(err)
	}
	outside := strings.Trim(string(quoted), `"`)
	plan := func(path, shared string) (wire.Plan, error) {
		return PlanForConsole(context.Background(), path, home, canonicalDir(t), canonicalDir(t), wire.PlanRequest{
			MachineName: "laptop", RepositoryID: "cfgrepo_1", RepositoryName: "me/dotfiles", CloneURL: "https://git.example.test/acme/config.git", Branch: "main", Transport: "https",
			Mode: ModePullOnly, TeamPolicy: true, SharedConfig: &wire.SharedFile{Revision: "head", Content: shared},
		})
	}
	const file = `{"mode": "bidirectional", "automatic_updates": false}`
	const shared = `{"mode": "push_only", "paths": {"shell/zshrc": {"local_path": "~/.zshrc", "kind": "file"}}}`
	path := machineSource(t, file)
	planned, err := plan(path, shared)
	if err != nil || planned.Mode != ModePullOnly || !planned.AutomaticUpdates || len(planned.PathRules) != 1 {
		t.Fatalf("%+v %v", planned, err)
	}
	if data, _ := os.ReadFile(path); string(data) != file {
		t.Errorf("the machine's file was changed to %s", data)
	}
	source, err := ParseSourceConfig([]byte(shared), DefaultSourceConfigLimits())
	if err != nil {
		t.Fatal(err)
	}
	machine, err := LoadSourceConfig(path, DefaultSourceConfigLimits())
	if err != nil {
		t.Fatal(err)
	}
	if effective, err := MergeAssignedConfigs(source, machine, "laptop", home, true, true); err != nil || effective.Revision != planned.Revision {
		t.Errorf("the worker reads %s, planned %s (%v)", effective.Revision, planned.Revision, err)
	}
	at := func(local string) string { return `{"paths": {"x": {"local_path": "` + local + `", "kind": "file"}}}` }
	for name, tc := range map[string]struct{ file, shared, says string }{
		"an absolute path elsewhere":        {``, at(outside), "outside_home"},
		"up and out":                        {``, at("~/../x"), "unsupported_destination"},
		"the machine's file names it":       {at(outside), `{}`, "outside_home"},
		"only the include is the machine's": {`{"paths": {"x": {"include": ["a"]}}}`, `{"paths": {"x": {"local_path": "` + outside + `", "kind": "directory"}}}`, "outside_home"},
	} {
		var refused *PlanRefusal
		if _, err := plan(machineSource(t, tc.file), tc.shared); !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The same file started by its owner may name any place, as before.
	if _, err := consolePlan(t, machineSource(t, ""), at(outside), ModePullOnly); err != nil {
		t.Errorf("started by its owner: %v", err)
	}
}

// A repository a team's connection reads is pulled only, also when no policy started it, and the person's file stays as it is.
func TestPlanForConsoleOnlyPullsAReadOnlyRepository(t *testing.T) {
	const file = `{"mode": "bidirectional", "automatic_updates": false}`
	path := machineSource(t, file)
	home := canonicalDir(t)
	plan, err := PlanForConsole(context.Background(), path, home, canonicalDir(t), canonicalDir(t), wire.PlanRequest{
		MachineName: "laptop", RepositoryID: "cfgrepo_1", RepositoryName: "acme/config", CloneURL: "https://git.example.test/acme/config.git", Branch: "main", Transport: "https",
		Mode: ModePullOnly, ReadOnly: true, SharedConfig: &wire.SharedFile{Revision: "head", Content: `{}`},
	})
	if err != nil || plan.Mode != ModePullOnly || plan.AutomaticUpdates {
		t.Fatalf("%+v %v", plan, err)
	}
	machine, err := LoadSourceConfig(path, DefaultSourceConfigLimits())
	if err != nil {
		t.Fatal(err)
	}
	if effective, err := MergeAssignedConfigs(SourceConfig{}, machine, "laptop", home, false, true); err != nil || effective.Revision != plan.Revision {
		t.Fatalf("the worker reads %s, planned %s (%v)", effective.Revision, plan.Revision, err)
	}
	if data, _ := os.ReadFile(path); string(data) != file {
		t.Fatalf("the file was changed to %s", data)
	}
}
