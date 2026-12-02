package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// envHookSystemEnv is where the machine-wide hook lives; tests swap it for a temp root.
var envHookSystemEnv = func() systemenv.Env { return systemenv.Host(runtime.GOOS) }

// installSystemEnvironmentHook writes the hook line for every shell on this OS into the startup files
// all users read, and the machine record the hooks and the daemon check. A recipe machine runs it
// (the daemon, as root/SYSTEM) unless the recipe sets "env": {"shell": false}.
func installSystemEnvironmentHook(env systemenv.Env, pb string) ([]string, error) {
	files := env.Files()
	written := make([]string, 0, len(files))
	var failures []error
	for _, file := range files {
		line := envHookLine(file.Shell, pb)
		var err error
		if file.Owned {
			err = writeOwnedSystemHookFile(file.Path, file.Shell, line)
		} else {
			_, err = writeEnvHookLine(file.Path, line, file.First)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", file.Path, err))
			continue
		}
		written = append(written, file.Path)
	}
	body, err := json.Marshal(systemenv.Record{Schema: systemenv.RecordSchema, Files: written})
	if err == nil {
		recordPath := env.RecordPath()
		if err = os.MkdirAll(filepath.Dir(recordPath), 0o755); err == nil {
			err = atomicfile.Write(recordPath, body, atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1})
		}
	}
	if err != nil {
		failures = append(failures, fmt.Errorf("record the machine ENV hook: %w", err))
	}
	return written, errors.Join(failures...)
}

// writeOwnedSystemHookFile writes a file only the hook uses (profile.d, fish conf.d): one comment
// line and the hook line, readable by everyone.
func writeOwnedSystemHookFile(path, shell, line string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body := "# Paperboat: loads this machine's recipe ENV in every shell. `pb uninstall` removes this file.\n" + line + "\n"
	return atomicfile.Write(path, []byte(body), atomicfile.Options{Mode: 0o644, OwnerUID: -1, OwnerGID: -1})
}

// removeSystemEnvironmentHook takes the hook out of every system file it may be in (the recorded ones
// and every one this OS would get now) and removes the record. It reports the files it changed.
func removeSystemEnvironmentHook(env systemenv.Env) ([]string, error) {
	paths := map[string]bool{}
	owned := map[string]bool{}
	var order []string
	add := func(path string, isOwned bool) {
		if !paths[path] {
			paths[path] = true
			order = append(order, path)
		}
		if isOwned {
			owned[path] = true
		}
	}
	for _, file := range env.Files() {
		add(file.Path, file.Owned)
	}
	recordPath := env.RecordPath()
	if record, err := readSystemEnvHookRecord(env); err == nil {
		for _, path := range record.Files {
			add(path, strings.HasSuffix(path, "paperboat-env.sh") || strings.HasSuffix(path, "paperboat-env.fish"))
		}
	}
	removed := []string{}
	var failures []error
	for _, path := range order {
		changed, err := removeSystemHookFile(path, owned[path])
		if err != nil {
			failures = append(failures, fmt.Errorf("update %s: %w", path, err))
		} else if changed {
			removed = append(removed, path)
		}
	}
	if err := os.Remove(recordPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		failures = append(failures, fmt.Errorf("remove %s: %w", recordPath, err))
	}
	return removed, errors.Join(failures...)
}

func removeSystemHookFile(path string, owned bool) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() { // never follow a link a user planted in a system path
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	kept, found := removeEnvHookLines(string(data))
	if found == 0 {
		return false, nil
	}
	if owned {
		return true, os.Remove(path)
	}
	return true, atomicfile.Write(path, []byte(kept), atomicfile.Options{Mode: info.Mode().Perm(), OwnerUID: -1, OwnerGID: -1})
}

// systemEnvHookLeftovers are the system files that still carry the hook, and the record; empty after
// a clean uninstall.
func systemEnvHookLeftovers(env systemenv.Env) []string {
	var left []string
	for _, file := range env.Files() {
		if data, err := os.ReadFile(file.Path); err == nil {
			if _, found := removeEnvHookLines(string(data)); found > 0 {
				left = append(left, file.Path)
			}
		}
	}
	if _, err := os.Lstat(env.RecordPath()); err == nil {
		left = append(left, env.RecordPath())
	}
	return left
}

func readSystemEnvHookRecord(env systemenv.Env) (systemenv.Record, error) {
	var record systemenv.Record
	file, err := os.Open(env.RecordPath())
	if err != nil {
		return record, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, err
	}
	if record.Schema != systemenv.RecordSchema {
		return record, errors.New("invalid machine ENV hook record")
	}
	return record, nil
}

// loadSystemEnvironmentHook is the hook for a user with no hook of their own: when the machine-wide
// hook is installed, the daemon serves the recipe's values over its local socket. Without the record
// it is quiet.
func loadSystemEnvironmentHook(ctx context.Context, env systemenv.Env) envHookResult {
	if _, err := readSystemEnvHookRecord(env); err != nil {
		return envHookResult{quiet: true}
	}
	values, err := requestSystemEnvironment(ctx, env.SocketPath())
	if err != nil {
		if ctx.Err() != nil {
			return envHookResult{reason: "the Paperboat daemon did not answer in time"}
		}
		return envHookResult{reason: "the Paperboat daemon did not serve this machine's ENV"}
	}
	return envHookResult{values: values}
}

func requestSystemEnvironment(ctx context.Context, socket string) ([]string, error) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://paperboat"+systemenv.ValuesPath, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daemon answered %d", response.StatusCode)
	}
	var body struct {
		Values []string `json:"values"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, systemenv.MaxResponse)).Decode(&body); err != nil {
		return nil, err
	}
	values := body.Values[:0]
	for _, entry := range body.Values {
		if name, value, ok := strings.Cut(entry, "="); ok && envHookName(name) && !strings.ContainsRune(value, 0) {
			values = append(values, entry)
		}
	}
	return values, nil
}

// systemEnvironmentHookStatus is the machine-wide line of `pb env hook --status`.
func systemEnvironmentHookStatus(ctx context.Context, env systemenv.Env) string {
	record, err := readSystemEnvHookRecord(env)
	if err != nil {
		return "Machine-wide ENV hook (recipe): not installed."
	}
	return fmt.Sprintf("Machine-wide ENV hook (recipe): in %s. %s", strings.Join(record.Files, ", "), loadSystemEnvironmentHook(ctx, env).summary())
}

// runSystemEnvironmentHook handles `pb env hook --install|--uninstall --system`.
func runSystemEnvironmentHook(command *cobra.Command, install bool) error {
	env := envHookSystemEnv()
	out := command.OutOrStdout()
	if install {
		written, err := installSystemEnvironmentHook(env, envHookExecutable())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Machine-wide Paperboat ENV hook installed in %s.\n", strings.Join(written, ", "))
		return err
	}
	removed, err := removeSystemEnvironmentHook(env)
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		_, err = fmt.Fprintln(out, "Machine-wide Paperboat ENV hook was not installed; nothing changed.")
		return err
	}
	_, err = fmt.Fprintf(out, "Machine-wide Paperboat ENV hook removed from %s.\n", strings.Join(removed, ", "))
	return err
}

// printRecipeValues is the hidden `pb env hook --recipe-values`: the daemon runs it (as the user that
// holds the recipe key) to serve the values on its socket. JSON on stdout, never logged.
func printRecipeValues(command *cobra.Command) error {
	values, err := recipeVaultEnvironment(command.Context(), command)
	if err != nil {
		return err
	}
	if values == nil {
		values = []string{}
	}
	return json.NewEncoder(command.OutOrStdout()).Encode(map[string][]string{"values": values})
}

// doctorSystemEnvHookCheck reports the machine-wide hook of a recipe machine: installed, and the
// daemon serving its values to local users.
func doctorSystemEnvHookCheck(ctx context.Context, env systemenv.Env) doctorpkg.Check {
	check := doctorpkg.Check{Category: "env", Code: "env_system_hook", Status: doctorpkg.StatusPass}
	result := loadSystemEnvironmentHook(ctx, env)
	switch {
	case result.quiet:
		check.Summary = "Machine-wide ENV hook: not installed."
	case result.reason != "":
		check.Status = doctorpkg.StatusWarning
		check.Summary = "Machine-wide ENV hook is installed but " + result.reason + "."
		check.Recovery = "Restart the Paperboat daemon (or reboot); services should use `pb env run -- <command>`."
	default:
		check.Summary = "Machine-wide ENV hook: installed; " + result.summary()
	}
	return check
}
