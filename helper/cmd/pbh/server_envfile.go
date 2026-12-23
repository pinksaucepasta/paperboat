package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

// settingsPath is the one settings file (prior art: Headscale's one config file whose secrets are a value or a file
// path, ~/ref/headscale/docs/ref/configuration-options.md "Secrets"; NetBird's one setup.env,
// ~/ref/netbird/infrastructure_files/setup.env.example). Tests use their own.
var settingsPath = installation.SettingsFile

// loadSettings reads the settings file for a command that needs it.
func loadSettings() (*settings.File, error) {
	file, err := settings.Load(settingsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, commandError(settingsPath + " does not exist: run pbh and answer its questions, or put the file in place and run pbh apply")
	}
	if err != nil {
		return nil, commandError(err.Error())
	}
	return file, nil
}

// pbhSetting is one of pbh's own settings (installation.PbhReads), "" without a file, or for a user who may not read
// it. A file with a mistake counts as none here: pbh apply is what names the mistake.
func pbhSetting(name string) string {
	file, err := settings.Load(settingsPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(file.Get(name))
}

// envFileChange is what the server's containers read, made from the settings file: the server's plain settings as
// KEY=VALUE lines, and every secret as NAME_FILE naming a file of its own, so no secret is in a container's environment.
type envFileChange struct {
	content       []byte
	secrets       map[string]string // file name in the secrets directory -> value
	domain, email string            // PAPERBOAT_DOMAIN and PAPERBOAT_OPERATOR_EMAIL, which pbh's proxy needs too
}

// serverSettings takes the server's part out of the settings file and checks every name in it: one that neither pbh nor
// the server knows is refused, so a typo is found. extra are settings the parts on this machine give the server.
func serverSettings(file *settings.File, extra map[string]string, secretsDir string) (envFileChange, error) {
	change := envFileChange{secrets: map[string]string{}}
	values := map[string]string{}
	add := func(name, value string) error {
		if !serverenv.Secret(name) {
			values[name] = value
			return nil
		}
		if v := strings.TrimSpace(value); v == "" || strings.ContainsRune(v, 0) || len(v) > containers.MaxServerSecretBytes {
			return fmt.Errorf("%s must be non-empty text of at most 64 KiB", name)
		}
		change.secrets[containers.SecretFile(name)] = value
		values[name+"_FILE"] = filepath.Join(secretsDir, containers.SecretFile(name))
		return nil
	}
	for _, s := range file.All() {
		name, isFile := strings.CutSuffix(s.Name, "_FILE")
		if installation.PbhReads(name) {
			continue
		}
		value := s.Value
		var err error
		switch {
		case serverenv.Secret(name):
			if isFile {
				var data []byte
				if data, err = settings.ReadBounded(value); err != nil {
					err = fmt.Errorf("%s: %w", s.Name, err)
				}
				value = string(data)
			}
		case isFile || !serverenv.Allowed(name):
			err = refusedSetting(s.Name)
		}
		if err == nil {
			err = add(name, value)
		}
		if err != nil {
			return change, fmt.Errorf("line %d: %w", s.Line, err)
		}
	}
	for name, value := range extra {
		if err := add(name, value); err != nil {
			return change, err
		}
	}
	change.domain, change.email = values["PAPERBOAT_DOMAIN"], values["PAPERBOAT_OPERATOR_EMAIL"]
	for _, needed := range []string{"PAPERBOAT_DOMAIN", "PAPERBOAT_OPERATOR_EMAIL"} {
		if values[needed] == "" {
			return change, fmt.Errorf("%s is missing", needed)
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out strings.Builder
	for _, k := range keys {
		out.WriteString(k + "=" + values[k] + "\n")
	}
	change.content = []byte(out.String())
	return change, nil
}

func refusedSetting(key string) error {
	switch {
	case serverenv.PbhOwned(key):
		return fmt.Errorf("%s is set by pbh, not the settings file", key)
	case strings.HasSuffix(key, "_FILE"):
		return fmt.Errorf("%s: the server reads no secret by that name", key)
	case strings.HasPrefix(key, "PAPERBOAT_"):
		return fmt.Errorf("the server image does not know %s", key)
	}
	return fmt.Errorf("%s is not a PAPERBOAT_ setting", key)
}

func (e envFileChange) apply(dir string) error {
	return containers.WritePrivateFile(containers.ServerEnvFile(dir), e.content)
}

// pruneSecrets deletes the secret files the settings no longer name (an install snapshot keeps them for a rollback).
func (e envFileChange) pruneSecrets(dir string) error {
	entries, err := os.ReadDir(containers.ServerSecretsDir(dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if _, keep := e.secrets[entry.Name()]; !keep {
			errs = append(errs, os.Remove(filepath.Join(containers.ServerSecretsDir(dir), entry.Name())))
		}
	}
	return errors.Join(errs...)
}
