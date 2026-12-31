// Package agentskill holds the skill that teaches AI agents to use pb and keeps it in the login user's home.
//
// Format: the open Agent Skills standard (agentskills.io/specification). ~/.agents/skills is the shared folder of that
// standard's clients; agents that do not read it get a copy in their own folder.
package agentskill

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Name is the skill's name and its folder's.
const Name = "paperboat"

//go:embed paperboat
var embedded embed.FS

// Agent is an AI agent pb knows: `pb mcp install` and the skill use this one list.
type Agent struct {
	ID, Title string
	// Home is the agent's own folder below the person's home, for one that does not always read ~/.agents/skills.
	Home string
}

// Agents and where each reads a person's skills (their own documentation, December 2026).
// A person's CLAUDE_CONFIG_DIR is not a fixed place: Sync is told of it.
var Agents = []Agent{
	{ID: "claude-code", Title: "Claude Code", Home: ".claude"},
	{ID: "claude-desktop", Title: "Claude Desktop"}, // reads no skill folder
	{ID: "codex", Title: "Codex"},
	{ID: "cursor", Title: "Grok Build"}, // Cursor until November 2026; its files are still named after it
	{ID: "vscode", Title: "VS Code"},
	{ID: "copilot-cli", Title: "Copilot CLI"},
	{ID: "antigravity", Title: "Antigravity", Home: ".gemini/config"}, // its app and CLI read the shared folder, its IDE does not
	{ID: "gemini-cli", Title: "Gemini CLI"},
	{ID: "devin-desktop", Title: "Devin Desktop"},
	{ID: "zed", Title: "Zed"},
	{ID: "opencode", Title: "OpenCode"},
	{ID: "kilo", Title: "Kilo Code"},
	{ID: "cline", Title: "Cline CLI"},
	{ID: "kiro", Title: "Kiro", Home: ".kiro"}, // its CLI reads the shared folder since 3.7.1, its IDE does not say so
	{ID: "junie", Title: "Junie"},
	{ID: "goose", Title: "Goose"},
	{ID: "amp", Title: "Amp"},
	{ID: "warp", Title: "Warp"},
	{ID: "droid", Title: "Factory Droid"},
	{ID: "grok", Title: "Grok Build CLI"},
	{ID: "qwen-code", Title: "Qwen Code"},
	{ID: "kimi-code", Title: "Kimi Code"},
	{ID: "auggie", Title: "Auggie"},
	{ID: "lm-studio", Title: "LM Studio"}, // names no folder; "Use skills found in other apps" takes them from Codex and Claude Code
	{ID: "visual-studio", Title: "Visual Studio"},
}

// Title is an agent's name for people.
func Title(id string) string {
	for _, agent := range Agents {
		if agent.ID == id {
			return agent.Title
		}
	}
	return id
}

const (
	digestPrefix = "  digest: "
	mainFile     = "SKILL.md"
	// maxSkillFile bounds what is read from a folder of ours that a person may have changed.
	maxSkillFile = 1 << 20
)

var digestLine = regexp.MustCompile(`(?m)^` + digestPrefix + `([0-9a-f]{64})\n`)

// errNotOurs is a folder pb leaves alone: the person changed it or put it there, or a link is in the way.
var errNotOurs = errors.New("not written by pb, or changed since")

// Files is the skill as pb writes it: path to content. SKILL.md carries a digest of all of it, so pb knows its own
// unchanged copy again without keeping a record.
func Files() map[string]string {
	files := map[string]string{}
	_ = fs.WalkDir(embedded, Name, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := embedded.ReadFile(name)
		files[strings.TrimPrefix(name, Name+"/")] = strings.ReplaceAll(string(content), "\r\n", "\n")
		return err
	})
	files[mainFile] = strings.Replace(files[mainFile], "metadata:\n", "metadata:\n"+digestPrefix+digest(files)+"\n", 1)
	return files
}

func digest(files map[string]string) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	sum := sha256.New()
	for _, name := range names {
		content := files[name]
		if name == mainFile {
			content = digestLine.ReplaceAllString(content, "")
		}
		fmt.Fprintf(sum, "%s\x00%d\x00%s", name, len(content), content)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Sync writes the skill into home (on) or takes pb's own copies out (off). It returns the skill folders that hold
// pb's current copy afterwards, and whether anything was written now. A folder that is not pb's stays as it is.
// claude is the folder Claude Code uses instead of ~/.claude (CLAUDE_CONFIG_DIR), or empty; it may be outside home.
func Sync(home, claude string, on bool) (folders []string, changed bool, err error) {
	root, err := openHome(home)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	folders, changed, err = syncTargets(root, home, targets(root), on)
	if claude == "" || filepath.Clean(claude) == filepath.Join(home, ".claude") {
		return folders, changed, err
	}
	own, openErr := openHome(claude)
	if openErr != nil { // not there (yet), a link or another account's: as for an agent that is not in use
		return folders, changed, err
	}
	defer own.Close()
	more, wrote, ownErr := syncTargets(own, claude, []string{path.Join("skills", Name)}, on)
	return append(folders, more...), changed || wrote, errors.Join(err, ownErr)
}

// Leave takes pb's own copy out of a folder that Claude Code used before (an earlier CLAUDE_CONFIG_DIR).
func Leave(claude string) error {
	root, err := openHome(claude)
	if err != nil { // gone, a link or another account's: as in Sync
		return nil
	}
	defer root.Close()
	_, _, err = syncTargets(root, claude, []string{path.Join("skills", Name)}, false)
	return err
}

func syncTargets(root *os.Root, home string, targets []string, on bool) (folders []string, changed bool, err error) {
	files := Files()
	for _, target := range targets {
		wrote, targetErr := syncFolder(root, target, files, on)
		if errors.Is(targetErr, errNotOurs) {
			continue
		}
		if targetErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", filepath.Join(home, filepath.FromSlash(target)), targetErr))
			continue
		}
		changed = changed || wrote
		if on {
			folders = append(folders, filepath.Join(home, filepath.FromSlash(target)))
		}
	}
	return folders, changed, err
}

// openHome opens the calling account's own home, or its Claude Code folder. Everything below it goes through os.Root, so no link leads outside.
func openHome(home string) (*os.Root, error) {
	info, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(home) || !info.IsDir() || !ownedByCaller(info) {
		return nil, fmt.Errorf("%s is not a folder of this account", home)
	}
	return os.OpenRoot(home)
}

func targets(root *os.Root) []string {
	result := []string{path.Join(".agents/skills", Name)}
	for _, agent := range Agents {
		if agent.Home == "" {
			continue
		}
		if info, err := root.Lstat(agent.Home); err == nil && info.IsDir() { // the agent is in use here
			result = append(result, path.Join(agent.Home, "skills", Name))
		}
	}
	return result
}

func syncFolder(root *os.Root, target string, files map[string]string, on bool) (bool, error) {
	parent := path.Dir(target)
	if err := plainFolders(root, parent, on); err != nil {
		if !on && errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	present, err := ownDigest(root, target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !on {
			return false, nil
		}
	case err != nil:
		return false, err
	case on && present == digest(files):
		return false, nil
	}
	aside := path.Join(parent, "."+Name+"-"+rand.Text())
	if !on {
		if err := rename(root, target, aside); err != nil {
			return false, err
		}
		err := root.RemoveAll(aside)
		for folder := parent; folder != "."; folder = path.Dir(folder) {
			// Stop at the agent's own folder, or where the person keeps something else.
			if slices.ContainsFunc(Agents, func(agent Agent) bool { return agent.Home == folder }) || root.Remove(folder) != nil {
				break
			}
		}
		return true, err
	}
	fresh := path.Join(parent, "."+Name+"-"+rand.Text())
	defer root.RemoveAll(fresh)
	for name, content := range files {
		if err := root.MkdirAll(path.Dir(path.Join(fresh, name)), 0o755); err != nil {
			return false, err
		}
		if err := root.WriteFile(path.Join(fresh, name), []byte(content), 0o644); err != nil {
			return false, err
		}
	}
	if present != "" {
		if err := rename(root, target, aside); err != nil {
			return false, err
		}
		defer root.RemoveAll(aside)
	}
	if err := rename(root, fresh, target); err != nil {
		if now, readErr := ownDigest(root, target); readErr == nil && now == digest(files) {
			return false, nil // the daemon and a pb command wrote it at the same moment
		}
		if present != "" {
			err = errors.Join(err, rename(root, aside, target))
		}
		return false, err
	}
	return true, nil
}

// plainFolders checks that every part of folder is a real folder, not a link, and creates the missing ones.
func plainFolders(root *os.Root, folder string, create bool) error {
	at := ""
	for part := range strings.SplitSeq(folder, "/") {
		at = path.Join(at, part)
		info, err := root.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = root.Mkdir(at, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = root.Lstat(at)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errNotOurs
		}
	}
	return nil
}

// ownDigest is the digest of the copy in target when pb wrote it and nobody changed it; errNotOurs otherwise.
func ownDigest(root *os.Root, target string) (string, error) {
	info, err := root.Lstat(target)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errNotOurs
	}
	files, folders := map[string]string{}, map[string]bool{target: true}
	err = fs.WalkDir(root.FS(), target, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			folders[name] = true
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > maxSkillFile || len(files) == 100 {
			return errNotOurs
		}
		content, err := root.ReadFile(name)
		files[strings.TrimPrefix(name, target+"/")] = string(content)
		return err
	})
	if err != nil {
		return "", err
	}
	for name := range files {
		delete(folders, path.Dir(path.Join(target, name)))
	}
	if len(folders) > 0 { // pb writes no empty folder and none that holds only folders
		return "", errNotOurs
	}
	stated := digestLine.FindStringSubmatch(files[mainFile])
	if stated == nil || stated[1] != digest(files) {
		return "", errNotOurs
	}
	return stated[1], nil
}

func rename(root *os.Root, from, to string) error {
	for attempt := 0; ; attempt++ {
		err := root.Rename(from, to)
		if err == nil || attempt == 5 || runtime.GOOS != "windows" {
			return err
		}
		//paperboat:allow-source-policy sleep owner=agent-skill reason=bounded-windows-sharing-retry
		time.Sleep(100 * time.Millisecond) // Windows refuses while an agent reads the folder
	}
}
