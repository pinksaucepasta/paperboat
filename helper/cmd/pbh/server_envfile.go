package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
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
	pages         map[string][]byte // page -> its settings (containers.PageSettingsFile)
	domain, email string            // PAPERBOAT_DOMAIN and PAPERBOAT_OPERATOR_EMAIL, which pbh's proxy needs too
}

// setByPbh are the server's settings pbh gives it itself (its proxy, slots, state and release directories, the storage it
// runs, and error reporting on only with the owner's own DSN); the file may not.
var setByPbh = []string{
	"PAPERBOAT_ENV", "PAPERBOAT_HTTP_ADDRESS", "PAPERBOAT_STATE_DIRECTORY",
	"PAPERBOAT_RELEASE_DIRECTORY", "PAPERBOAT_TRUSTED_PROXY_CIDRS", "PAPERBOAT_SENTRY_ENABLED", "PAPERBOAT_SENTRY_INTERNAL_ADDRESS", "PAPERBOAT_SENTRY_PROJECT_DSNS",
	"PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT", "PAPERBOAT_DIAGNOSTICS_OBJECT_REGION", "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET", "PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS",
	"PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE", "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY", "PAPERBOAT_DIAGNOSTICS_SECRET_KEY",
}

// askServer is replaced by tests (it runs the server image).
var askServer = containers.AskServerSettings

// serverSettings takes the server's part out of the settings file and checks every name in it against known, the names the
// server image reads: one that neither pbh nor the image knows is refused, so a typo is found. extra are settings the parts
// on this machine give the server.
func serverSettings(file *settings.File, extra map[string]string, secretsDir string, known containers.ServerSettingNames) (envFileChange, error) {
	secret := func(name string) bool { return slices.Contains(known.Secrets, name) }
	change := envFileChange{secrets: map[string]string{}}
	values := map[string]string{}
	add := func(name, value string) error {
		if !secret(name) {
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
		case slices.Contains(setByPbh, name):
			err = fmt.Errorf("%s is set by pbh, not the settings file", s.Name)
		case secret(name):
			if isFile {
				var data []byte
				if data, err = settings.ReadBounded(value); err != nil {
					err = fmt.Errorf("%s: %w", s.Name, err)
				}
				value = string(data)
			}
		case name == reporting.RequiredEnv && !slices.Contains(known.Plain, name):
			continue // pbh reads it
		case isFile || !slices.Contains(known.Plain, name):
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
		if !secret(name) && !slices.Contains(known.Plain, name) { // never a key in plain sight because the image does not know it
			return change, fmt.Errorf("the server image does not read %s, which this pbh needs; use the images of one release", name)
		}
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
	case strings.HasSuffix(key, "_FILE"):
		return fmt.Errorf("%s: the server reads no secret by that name", key)
	case strings.HasPrefix(key, "PAPERBOAT_"):
		return fmt.Errorf("the server image does not know %s", key)
	}
	return fmt.Errorf("%s is not a PAPERBOAT_ setting", key)
}

func (e envFileChange) apply(dir string) error {
	for page, content := range e.pages {
		if err := containers.WritePrivateFile(containers.PageSettingsFile(dir, page), content); err != nil {
			return err
		}
	}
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
