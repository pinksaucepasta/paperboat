package agentskill

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// The limits of the open standard (agentskills.io/specification) and of Anthropic's guide for skill authors.
func TestSkillFollowsTheStandard(t *testing.T) {
	files := Files()
	front, body, ok := strings.Cut(strings.TrimPrefix(files[mainFile], "---\n"), "\n---\n")
	if !ok || !strings.HasPrefix(files[mainFile], "---\n") {
		t.Fatal("no frontmatter")
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(front, "\n") {
		if key, value, ok := strings.Cut(line, ": "); ok {
			fields[key] = value
		}
	}
	description := fields["description"]
	if fields["name"] != Name || description == "" || len(description) > 1024 || strings.ContainsAny(description, "<>") || strings.Contains(description, ": ") || len(fields["compatibility"]) > 500 {
		t.Errorf("frontmatter %q", fields)
	}
	if lines := strings.Count(body, "\n"); lines > 150 {
		t.Errorf("SKILL.md has %d lines; move details into references", lines)
	}
	linked := map[string]bool{mainFile: true}
	for _, link := range regexp.MustCompile(`\]\(([^)]+)\)`).FindAllStringSubmatch(body, -1) {
		if _, ok := files[link[1]]; !ok {
			t.Errorf("SKILL.md links to %s, which is not there", link[1])
		}
		linked[link[1]] = true
	}
	for name, content := range files {
		if !linked[name] {
			t.Errorf("SKILL.md does not name %s", name)
		}
		if name != mainFile && strings.Count(content, "\n") > 100 {
			t.Errorf("%s has over 100 lines and no table of contents", name)
		}
	}
}

func sync(t *testing.T, home string, on, wantChanged bool, want ...string) {
	t.Helper()
	folders, changed, err := Sync(home, nil, on)
	if err != nil || changed != wantChanged || len(folders) != len(want) {
		t.Fatalf("Sync(%t) = %v, %t, %v; want %v, %t", on, folders, changed, err, want, wantChanged)
	}
	for i, folder := range want {
		if folders[i] != filepath.Join(home, folder) {
			t.Fatalf("folders %v, want %v", folders, want)
		}
	}
	for _, parent := range []string{".agents/skills", ".claude/skills"} { // nothing half-written stays
		entries, _ := os.ReadDir(filepath.Join(home, parent))
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				t.Fatalf("left %s in %s", entry.Name(), parent)
			}
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const shared, claude = ".agents/skills/paperboat", ".claude/skills/paperboat"

func TestSyncWritesUpdatesAndRemovesOnlyItsOwn(t *testing.T) {
	home := t.TempDir()
	sync(t, home, true, true, shared)
	sync(t, home, true, false, shared)

	// Claude Code came later, with a skill of the person's own.
	write(t, filepath.Join(home, ".claude/skills/mine/SKILL.md"), "mine")
	sync(t, home, true, true, shared, claude)

	// An older version of pb's own is replaced as a whole.
	old := map[string]string{mainFile: "---\nname: paperboat\nmetadata:\n---\nold", "references/gone.md": "old"}
	old[mainFile] = strings.Replace(old[mainFile], "metadata:\n", "metadata:\n"+digestPrefix+digest(old)+"\n", 1)
	if err := os.RemoveAll(filepath.Join(home, shared)); err != nil {
		t.Fatal(err)
	}
	for name, content := range old {
		write(t, filepath.Join(home, shared, name), content)
	}
	sync(t, home, true, true, shared, claude)
	if _, err := os.Stat(filepath.Join(home, shared, "references/gone.md")); !os.IsNotExist(err) {
		t.Fatal("a file of the older version stayed")
	}

	sync(t, home, false, true)
	sync(t, home, false, false)
	if _, err := os.Stat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatal("the empty shared folder stayed")
	}
	if content, _ := os.ReadFile(filepath.Join(home, ".claude/skills/mine/SKILL.md")); string(content) != "mine" {
		t.Fatal("the person's own skill was touched")
	}
}

// Every agent with a folder of its own gets a copy when it is in use, and keeps its folder when the skill goes.
func TestSyncReachesEveryAgentFolder(t *testing.T) {
	home := t.TempDir()
	want := []string{shared}
	for _, agent := range Agents {
		if agent.Home != "" {
			if err := os.MkdirAll(filepath.Join(home, agent.Home), 0o755); err != nil {
				t.Fatal(err)
			}
			want = append(want, agent.Home+"/skills/"+Name)
		}
	}
	before := tree(t, home)
	sync(t, home, true, true, want...)
	sync(t, home, false, true)
	if after := tree(t, home); after != before {
		t.Fatalf("left:\n%s\nwas:\n%s", after, before)
	}
}

// Claude Code with CLAUDE_CONFIG_DIR reads its skills there, also outside the home.
func TestSyncFollowsClaudeConfigDir(t *testing.T) {
	home, claude := t.TempDir(), filepath.Join(t.TempDir(), "claude")
	if folders, _, err := Sync(home, []string{claude}, true); err != nil || len(folders) != 1 {
		t.Fatalf("a folder that is not there: %v, %v", folders, err)
	}
	write(t, filepath.Join(claude, "settings.json"), "{}")
	before := tree(t, claude)
	skill := filepath.Join(claude, "skills", Name)
	if folders, changed, err := Sync(home, []string{claude}, true); err != nil || !changed || len(folders) != 2 || folders[1] != skill {
		t.Fatalf("on: %v, %t, %v", folders, changed, err)
	}
	if _, err := os.Stat(filepath.Join(skill, mainFile)); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := Sync(home, []string{claude}, false); err != nil || !changed {
		t.Fatalf("off: %t, %v", changed, err)
	}
	if after := tree(t, claude); after != before {
		t.Fatalf("left:\n%s\nwas:\n%s", after, before)
	}
}

func TestSyncLeavesWhatThePersonChanged(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, folder string){
		"edited": func(t *testing.T, folder string) {
			content, _ := os.ReadFile(filepath.Join(folder, mainFile))
			write(t, filepath.Join(folder, mainFile), string(content)+"my note\n")
		},
		"file added":   func(t *testing.T, folder string) { write(t, filepath.Join(folder, "notes.md"), "my note\n") },
		"folder added": func(t *testing.T, folder string) { _ = os.Mkdir(filepath.Join(folder, "drafts"), 0o755) },
		"file removed": func(t *testing.T, folder string) { _ = os.Remove(filepath.Join(folder, "references/problems.md")) },
		"their own": func(t *testing.T, folder string) {
			_ = os.RemoveAll(folder)
			write(t, filepath.Join(folder, mainFile), "---\nname: paperboat\n---\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			sync(t, home, true, true, shared)
			change(t, filepath.Join(home, shared))
			before := tree(t, home)
			sync(t, home, true, false)
			sync(t, home, false, false)
			if after := tree(t, home); after != before {
				t.Fatalf("changed:\n%s\nwas:\n%s", after, before)
			}
		})
	}
}

func tree(t *testing.T, home string) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			all.WriteString(path + "/\n")
			return nil
		}
		content, err := os.ReadFile(path)
		all.WriteString(path + "\n" + string(content))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// A link anywhere on the way is refused, so pb never writes or deletes through one.
func TestSyncFollowsNoLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	for _, at := range []string{".agents", ".agents/skills", shared, ".claude", ".claude/skills", shared + "/references"} {
		t.Run(at, func(t *testing.T) {
			home, elsewhere := t.TempDir(), t.TempDir()
			if strings.HasSuffix(at, "references") {
				sync(t, home, true, true, shared)
				if err := os.RemoveAll(filepath.Join(home, at)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(home, at)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(home, at)); err != nil {
				t.Fatal(err)
			}
			for _, on := range []bool{true, false} {
				if _, _, err := Sync(home, nil, on); err != nil {
					t.Fatal(err)
				}
				if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
					t.Fatalf("wrote through the link: %v", entries)
				}
				if info, err := os.Lstat(filepath.Join(home, at)); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("the link is gone: %v", err)
				}
			}
		})
	}
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Sync(link, nil, true); err == nil {
		t.Fatal("a linked home was accepted")
	}
}
