// Package ownedpaths says what `pb uninstall` and `pb reset` may remove from a person's folders. Everything in
// statedir.Base() is Paperboat's and is not listed. The names here are the ones Paperboat uses where a person may keep
// files too: its folders in the account's configuration and cache folders (userpaths hands out no other name there) and
// the folders a person names (--state-root, auth.profile_dir).
package ownedpaths

import (
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Tree maps the name patterns (path.Match, lower case) of a directory's owned entries to what they hold. A nil Tree is
// owned whole: a file, or a folder only Paperboat fills.
type Tree map[string]Tree

// hex32 is a generated name of 16 bytes in hex.
var hex32 = strings.Repeat("[0-9a-f]", 32)

// profile is auth.profile_dir. A person may keep own credentials in a folder of that name, so its folders are not
// owned whole.
var profile = Tree{
	// <issuer key>.json, its journal and its locks
	"profiles":                    {hex32 + ".json": nil, hex32 + ".json.*": nil},
	"transactions":                {hex32 + ".json": nil},
	"pending-revocations":         {hex32 + ".json": nil, hex32 + "-" + hex32 + ".json": nil},
	"secrets":                     {"*.secret": nil},
	"environment-vaults":          {"*.sealed": nil},
	hex32 + hex32 + ".dpapi":      nil, // Windows secret store
	"peer-network-config-v1-*":    nil,
	"peer-network-relays-v1-*":    nil,
	"peer-local-trust-v1-*":       nil,
	"environment-host-key-*":      nil,
	"network-fingerprint-secret*": nil,
}

// hostRuntime is the host runtime's state root (--state-root).
var hostRuntime = Tree{
	"machine-identity.json": nil, "runtime-identity.json": nil, "machine-registration.json": nil,
	"machine-control.json": nil, ".machine-control-*": nil, "network-fingerprint-secret.json": nil,
	".network-fingerprint-secret-*": nil, "peer-endpoint.json": nil, ".peer-endpoint-*": nil,
	"renewal-refused.json": nil, "renewal-backoff.json": nil, ".runtime-identity-renewal.lock": nil,
	"bandwidth-usage.json": nil, "bandwidth-usage-flows.json": nil, "bootstrap-resume.json": nil,
	"state.db": nil, "state.db-wal": nil, "state.db-shm": nil, "state.db-journal": nil, "state.db.reset-*": nil,
	"authorization": {"jwks.json": nil, "managed-ssh-ca-set.json": nil},
	"workflows":     {"tunnel-create": nil},
	"run":           {"pb.sock": nil, "daemon.sock": nil, "paperboat-ssh-agent.sock": nil, "ssh_known_hosts": nil},
	"daemon":        nil, "hostd": nil, "runtime": nil, "recordings": nil, "file-transfers": nil, "inbox-sums": nil, "tunnel": nil,
	"private-access": nil, "origin-credentials": nil, "config-sync": nil, "environment": nil, "peer-network": nil, "agent": nil,
	"updates": nil, "session-owners": nil,
}

// app is a folder named paperboat in the account's configuration or cache folder, or a configuration folder a person names.
var app = Tree{
	"config.json": nil, "*.json.workspaces": nil, "*.preferences.json": nil, "credentials-location.json": nil,
	"telemetry.jsonl": nil, "telemetry.jsonl.[0-9]*": nil, "config-sync.jsonc": nil, "installation-id": nil,
	"env-hook.json": nil, "env-hook.json.pending": nil, "recipe-env.json": nil, "recipe-env.json.pending": nil,
	"recipe-key.json": nil, "recipe-apply.json": nil, "replaces-machine.json": nil, "bugreport-recording.json": nil,
	"menu.json": nil, "menu.log": nil, "menu.lock": nil, "paperboat.png": nil, // the menu bar app
	"machineguard": nil, "elevation": {"request-*": nil},
	"credentials": profile,
}

// ForRoot is what Paperboat owns in the removal root at directory.
func ForRoot(directory string) Tree {
	if Within(statedir.Base(), directory) {
		return nil
	}
	if strings.EqualFold(filepath.Base(directory), "paperboat") {
		return app
	}
	return union(hostRuntime, profile)
}

// UserFile reports whether name may be created in Paperboat's folder in an account's configuration or cache folder.
func UserFile(name string) bool {
	first, _, _ := strings.Cut(filepath.ToSlash(name), "/")
	_, ok := app.Child(first)
	return ok
}

func union(trees ...Tree) Tree {
	result := Tree{}
	for _, tree := range trees {
		for pattern, child := range tree {
			result[pattern] = child
		}
	}
	return result
}

// The names every writer derives from its file: locks, quarantined copies and the temporary files of atomic writes
// (renameio: "."+name+digits).
var derived = lazyre.New(`(\.lock\.d\.stale-[0-9]+-[0-9]+|\.lock\.d|\.lock|\.corrupt|\.tmp|\.new)$`)
var temporary = lazyre.New(`^\.(.+?)[0-9]+$`)

// windowsTemporary is atomicfile's temporary file on Windows.
var windowsTemporary = lazyre.New(`^\.paperboat-[0-9a-f]{32}$`)

// Child reports whether name is owned in a directory holding tree, and what it holds in turn.
func (tree Tree) Child(name string) (Tree, bool) {
	if tree == nil {
		return nil, true
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		name = strings.ToLower(name)
	}
	if child, ok := tree[name]; ok {
		return child, true
	}
	for pattern, child := range tree {
		if ok, _ := path.Match(pattern, name); ok {
			return child, true
		}
	}
	if windowsTemporary.MatchString(name) {
		return nil, true
	}
	if base := derived.ReplaceAllString(name, ""); base != name {
		_, ok := tree.Child(base)
		return nil, ok
	}
	if match := temporary.FindStringSubmatch(name); match != nil {
		_, ok := tree.Child(match[1])
		return nil, ok
	}
	return nil, false
}
