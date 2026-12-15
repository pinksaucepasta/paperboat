package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

var envKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// envFileChange is the settings file an install applies; nil content keeps the stored one. The server's settings
// are one file in the format docker --env-file and systemd EnvironmentFile= read, with the server's own names (prior
// art: Headscale's one config file whose secrets are a value or a file path, ~/ref/headscale/docs/ref/
// configuration-options.md "Secrets"; NetBird's one setup.env, ~/ref/netbird/infrastructure_files/setup.env.example).
type envFileChange struct {
	content       []byte            // normalized KEY=VALUE lines, every secret as NAME_FILE naming its file below
	secrets       map[string]string // file name in the secrets directory -> value
	domain, email string            // PAPERBOAT_DOMAIN and PAPERBOAT_OPERATOR_EMAIL, which pbh's proxy needs too
}

func addEnvFileFlags(fs *flag.FlagSet) {
	fs.String("env-file", "", "the server's settings: KEY=VALUE lines with # comments (docker --env-file / systemd EnvironmentFile format), the names the server reads (server/deploy/.env.example); a secret as NAME=value or NAME_FILE=<path>, which pbh copies owner-only. Required at the first install; given again, it replaces the whole file")
}

func envFileFromFlags(fs *flag.FlagSet, dir string) (envFileChange, error) {
	path := fs.Lookup("env-file").Value.String()
	if path == "" {
		return envFileChange{}, nil
	}
	data, err := readTrustFile(trustFile{label: "server settings file"}, path)
	if err != nil {
		return envFileChange{}, err
	}
	readSecret := func(p string) ([]byte, error) { return readTrustFile(trustFile{label: "secret file"}, p) }
	change, err := parseServerEnvFile(string(data), containers.ServerSecretsDir(dir), readSecret)
	if err != nil {
		return envFileChange{}, commandError(path + ": " + err.Error())
	}
	return change, nil
}

// parseServerEnvFile checks every line against shared/serverenv and returns the normalized file: one KEY=VALUE per
// line, sorted, without comments or quotes (so docker --env-file reads exactly what systemd would), and every secret,
// given inline or as NAME_FILE, moved into secretsDir so the container's environment holds only its path.
func parseServerEnvFile(text, secretsDir string, readFile func(string) ([]byte, error)) (envFileChange, error) {
	values, change := map[string]string{}, envFileChange{secrets: map[string]string{}}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envKeyPattern.MatchString(key) {
			return change, fmt.Errorf("line %d: expected KEY=VALUE", i+1)
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) >= 0 {
			return change, fmt.Errorf("line %d: the value of %s has a control character", i+1, key)
		}
		name, file := strings.CutSuffix(key, "_FILE")
		switch {
		case serverenv.Secret(name):
			if file {
				data, err := readFile(value)
				if err != nil {
					return change, fmt.Errorf("line %d: %s: %w", i+1, key, err)
				}
				value = string(data)
			}
			if v := strings.TrimSpace(value); v == "" || strings.ContainsRune(v, 0) || len(v) > containers.MaxServerSecretBytes {
				return change, fmt.Errorf("line %d: %s must be non-empty text of at most 64 KiB", i+1, key)
			}
			change.secrets[containers.SecretFile(name)] = value
			key, value = name+"_FILE", filepath.Join(secretsDir, containers.SecretFile(name))
		case file || !serverenv.Allowed(key):
			return change, fmt.Errorf("line %d: %w", i+1, refusedServerEnvName(key))
		}
		if _, dup := values[key]; dup {
			return change, fmt.Errorf("line %d: %s is set twice", i+1, strings.TrimSuffix(key, "_FILE"))
		}
		values[key] = value
	}
	change.domain, change.email = values["PAPERBOAT_DOMAIN"], values["PAPERBOAT_OPERATOR_EMAIL"]
	if change.domain == "" || change.email == "" {
		return change, errors.New("PAPERBOAT_DOMAIN and PAPERBOAT_OPERATOR_EMAIL are required (the proxy serves api.<domain> and takes its certificates with that email)")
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

func refusedServerEnvName(key string) error {
	switch {
	case serverenv.PbhOwned(key):
		return fmt.Errorf("%s is set by pbh, not the settings file", key)
	case strings.HasSuffix(key, "_FILE"):
		return fmt.Errorf("%s: the server reads no secret by that name", key)
	case strings.HasPrefix(key, "PAPERBOAT_"):
		return fmt.Errorf("%s is not a setting the server reads (server/deploy/.env.example lists them)", key)
	}
	return fmt.Errorf("%s is not a PAPERBOAT_ setting", key)
}

func (e envFileChange) apply(dir string) error {
	if e.content == nil {
		return nil
	}
	return containers.WritePrivateFile(containers.ServerEnvFile(dir), e.content)
}

// result is the settings file's content after apply (nil: none), for checking a server before anything is written.
func (e envFileChange) result(dir string) []byte {
	if e.content != nil {
		return e.content
	}
	data, err := os.ReadFile(containers.ServerEnvFile(dir))
	if err != nil {
		return nil
	}
	return data
}

// pruneSecrets deletes the secret files a new settings file no longer names (an install snapshot keeps them for a
// rollback).
func (e envFileChange) pruneSecrets(dir string) error {
	if e.content == nil {
		return nil
	}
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
