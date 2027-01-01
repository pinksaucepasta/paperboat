package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
)

// accountStepName is the hidden `pb uninstall` step an administrator's uninstall runs as the login user.
const accountStepName = "__account"

// accountCleanup is what the step reports: sentences for the person, and what stays because Paperboat did not create it.
type accountCleanup struct {
	Notes []string `json:"notes,omitempty"`
	Left  []string `json:"left,omitempty"`
}

// accountVariables move folders pb writes into. sudo drops them, so the login user's own pb hands them to its re-run.
var accountVariables = []string{
	"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "CODEX_HOME", "GEMINI_CLI_HOME",
	"CLINE_MCP_SETTINGS_PATH", "GROK_HOME", "QWEN_HOME", "KIMI_CODE_HOME", "GOOSE_PATH_ROOT",
}

const accountEnvironmentFlag = "account-env"

const accountEnvironmentUnknown = "pb ran as root, so it could not see whether you set XDG_CONFIG_HOME, XDG_CACHE_HOME or a variable like CODEX_HOME. " +
	"If you did, look in those folders for a folder named paperboat and for the MCP server \"paperboat\" in your AI agents' settings."

// accountEnvironmentArgs tells the elevated re-run this process's values; the last one says that they were asked for.
func accountEnvironmentArgs() []string {
	var args []string
	for _, name := range accountVariables {
		if value := os.Getenv(name); filepath.IsAbs(value) {
			args = append(args, "--"+accountEnvironmentFlag+"="+name+"="+value)
		}
	}
	return append(args, "--"+accountEnvironmentFlag+"=")
}

// accountEnvironment is the environment the re-run was given; known is false when nobody gave one. Only the login user's
// own process gets these values, so they reach nothing that account cannot reach.
func accountEnvironment(command *cobra.Command) (environment []string, known bool) {
	values, _ := command.Flags().GetStringArray(accountEnvironmentFlag)
	for _, value := range values {
		name, path, _ := strings.Cut(value, "=")
		if slices.Contains(accountVariables, name) && filepath.IsAbs(path) {
			environment = append(environment, value)
		}
	}
	return environment, len(values) > 0
}

// cleanAccount removes what pb keeps in the login user's account outside statedir. An administrator's process has that
// account do it; a user's own uninstall does the rest in purgeUserPaperboatState.
func cleanAccount(command *cobra.Command) accountCleanup {
	output, ran, err := runAccountStep(command)
	if !ran {
		if runtime.GOOS != "windows" && os.Geteuid() == 0 {
			if record, recordErr := readInstall(); recordErr != nil || record.UID != 0 {
				return accountCleanup{}
			}
			return cleanOwnAccount(command) // root is the login user
		}
		return accountCleanup{Notes: removeMCPEntries(configuredServer(command))}
	}
	var done accountCleanup
	if err == nil {
		lines := bytes.Split(bytes.TrimSpace(output), []byte("\n")) // Windows hands over stderr too; the answer is the last line
		err = json.Unmarshal(lines[len(lines)-1], &done)
	}
	if err != nil {
		done.Notes = append(done.Notes, fmt.Sprintf("Paperboat's entries in AI agents and its saved sign-in could not be removed from your account (%v). "+
			"Take the MCP server \"paperboat\" out of your agents' settings, and \"paperboat\" out of your keychain or keyring.", err))
	}
	if _, known := accountEnvironment(command); !known && runtime.GOOS != "windows" {
		done.Notes = append(done.Notes, accountEnvironmentUnknown)
	}
	return done
}

func configuredServer(command *cobra.Command) string {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return ""
	}
	return cfg.ServerURL
}

// cleanOwnAccount is the step itself, in the login user's process.
func cleanOwnAccount(command *cobra.Command) accountCleanup {
	done := accountCleanup{Notes: removeMCPEntries(configuredServer(command))}
	if err := removeAgentSkill(command); err != nil { // before the configuration, which names the Claude Code folders
		done.Notes = append(done.Notes, fmt.Sprintf("Paperboat's skill for AI agents could not be removed (%v). Delete the folder skills/paperboat in ~/.agents and ~/.claude.", err))
	}
	note, err := removeSavedSignIns(signInsOutOfReach(command))
	if err != nil {
		note = fmt.Sprintf("Paperboat's saved sign-in could not be removed (%v). Remove the entries named \"paperboat\" from your keychain or keyring.", err)
	}
	if note != "" {
		done.Notes = append(done.Notes, note)
	}
	var folders []string
	if runtime.GOOS != "windows" { // there the cleanup helper removes them, after the elevation that uses one of them
		folders = userpaths.Folders()
	}
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		done.Notes = append(done.Notes, fmt.Sprintf("Paperboat's configuration could not be read (%v). If you set auth.profile_dir, remove Paperboat's files from that folder yourself.", err))
	} else if filepath.IsAbs(cfg.Auth.ProfileDir) {
		folders = append(folders, cfg.Auth.ProfileDir)
	}
	kept, err := uninstallInboxPaths(command)
	if err != nil {
		done.Notes = append(done.Notes, fmt.Sprintf("Paperboat's files in %s stay, because its Inbox could not be located (%v).", strings.Join(folders, ", "), err))
		return done
	}
	if receipts, err := userpaths.Config("machineguard"); err == nil {
		kept = append(kept, receipts) // the browser trust is undone from them, later (hostinstall.CleanUserHome)
	}
	for _, folder := range folders {
		if err := ownedpaths.Remove(folder, kept); err != nil {
			done.Notes = append(done.Notes, fmt.Sprintf("Paperboat's files in %s could not all be removed (%v). Remove them yourself.", folder, err))
		}
	}
	done.Left = ownedpaths.Foreign(folders, kept)
	return done
}

// signInRemovalLimit bounds the keychain or keyring, which can wait for a person who is not there.
var signInRemovalLimit = 20 * time.Second

const (
	signInsLocked = "The desktop keyring is locked, so any saved Paperboat sign-in stays there, though `pb` can no longer use it. " +
		"Unlock it and remove the entries named \"paperboat\"."
	signInsNoSession = "Your Paperboat sign-in is saved in the desktop keyring, which this session cannot reach. " +
		"It stays there, though `pb` can no longer use it: remove the entries named \"paperboat\" in your desktop session."
	signInsNoAnswer = "The keychain or keyring did not answer, so any saved Paperboat sign-in stays there. Unlock it and remove the entries named \"paperboat\"."
)

// signInsOutOfReach reports a sign-in kept in the desktop keyring (Linux) while this process has no session with it.
func signInsOutOfReach(command *cobra.Command) bool {
	if runtime.GOOS != "linux" || os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		return false
	}
	cfg, err := config.Load(configPathFlag(command))
	if err != nil || cfg.Auth.AllowFileFallback {
		return false
	}
	directory := cfg.Auth.ProfileDir
	if directory == "" {
		directory, _ = config.DefaultCredentialDir()
	}
	profiles, _ := filepath.Glob(filepath.Join(directory, "profiles", "*.json"))
	return len(profiles) > 0
}

// removeSavedSignIns empties Paperboat's part of the OS credential store. note says what stayed there and is never a
// failure; it returns within signInRemovalLimit.
func removeSavedSignIns(outOfReach bool) (note string, err error) {
	if outOfReach {
		return signInsNoSession, nil
	}
	type outcome struct {
		locked bool
		err    error
	}
	finished := make(chan outcome, 1)
	purge, locked := purgeCredentialStore, credentialStoreLocked
	go func() {
		err := purge()
		finished <- outcome{locked(), err}
	}()
	select {
	case result := <-finished:
		if result.locked {
			note = signInsLocked
		}
		return note, result.err
	case <-time.After(signInRemovalLimit):
		return signInsNoAnswer, nil
	}
}

// removeMCPEntries takes the servers `pb mcp install` wrote out of every AI agent's settings, each only while it is still
// exactly what pb wrote. Notes name what stays.
func removeMCPEntries(server string) (notes []string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return []string{fmt.Sprintf("Paperboat was not taken out of your AI agents: your home folder could not be found (%v).", err)}
	}
	//paperboat:allow-source-policy raw-user-path owner=mcp-install reason=other-agents-settings-files
	settings, err := os.UserConfigDir()
	if err != nil {
		return []string{fmt.Sprintf("Paperboat was not taken out of your AI agents: your settings folder could not be found (%v).", err)}
	}
	seen := map[string]bool{"": true}
	for _, agent := range mcpAgents() {
		path := agent.path(home, settings)
		if seen[path] {
			continue // another agent's file too, or not on this system
		}
		seen[path] = true
		if err := agent.removeOwn(path, server); err != nil {
			notes = append(notes, fmt.Sprintf("Left %s (%s) as it is: %v. If Paperboat is in it, take it out yourself.", path, agent.title, err))
		}
	}
	return notes
}

var (
	errMCPLinked  = errors.New("it is a link")
	errMCPChanged = errors.New("its Paperboat server was changed after pb wrote it")
)

func (a mcpAgent) removeOwn(path, server string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("it is not a file")
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	servers, err := a.servers(old)
	if err != nil {
		return err
	}
	next, changed := old, false
	for name, entry := range servers {
		if a.wrote(name, entry, server) {
			if next, _, _, err = a.edit(next, name, nil); err != nil {
				return err
			}
		} else if name == mcpDefaultName && mcpIsPaperboat(entry) {
			changed = true
		}
	}
	if string(next) != string(old) {
		if entry, err := os.Lstat(path); err != nil || !entry.Mode().IsRegular() {
			return errors.Join(err, errMCPLinked)
		}
		if err := mcpReplaceFile(path, old, next); err != nil {
			return err
		}
	}
	if changed {
		return errMCPChanged
	}
	return nil
}

// wrote reports whether entry is exactly what pb mcp install writes for this agent. Under another name (--name) it must
// also start this pb or connect to this server: the shape alone can be another product's.
func (a mcpAgent) wrote(name string, entry any, server string) bool {
	words, address := mcpParts(entry)
	wanted := mcpEntry{URL: address}
	if len(words) > 1 {
		wanted = mcpEntry{Command: words[0], Args: words[1:]}
	}
	if !mcpIsPaperboat(entry) || !mcpSameEntry(entry, a.entry(wanted)) {
		return false
	}
	if name == mcpDefaultName {
		return true
	}
	if wanted.URL != "" {
		address, _, _ := strings.Cut(wanted.URL, "?")
		return server != "" && address == strings.TrimRight(server, "/")+"/v1/mcp"
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	own, ownErr := os.Stat(self)
	started, startedErr := os.Stat(wanted.Command)
	return ownErr == nil && startedErr == nil && os.SameFile(own, started)
}
