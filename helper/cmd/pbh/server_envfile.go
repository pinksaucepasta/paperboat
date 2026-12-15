package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

var envKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// envFileChange is what install does to the stored extra settings: nothing, replace them, or remove them.
type envFileChange struct {
	content []byte // normalized KEY=VALUE lines
	remove  bool
}

func addEnvFileFlags(fs *flag.FlagSet) {
	fs.String("env-file", "", "file of extra server settings, KEY=VALUE lines with # comments (docker --env-file / systemd EnvironmentFile format); only plain settings are accepted, your flags win over it, a rerun replaces it")
	fs.Bool("remove-env-file", false, "delete the stored extra server settings")
}

func envFileFromFlags(fs *flag.FlagSet) (envFileChange, error) {
	path, remove := fs.Lookup("env-file").Value.String(), fs.Lookup("remove-env-file").Value.String() == "true"
	if path != "" && remove {
		return envFileChange{}, usage("give --env-file or --remove-env-file, not both")
	}
	if path == "" {
		return envFileChange{remove: remove}, nil
	}
	data, err := readTrustFile(trustFile{label: "server settings file"}, path)
	if err != nil {
		return envFileChange{}, err
	}
	content, err := parseServerEnvFile(string(data))
	if err != nil {
		return envFileChange{}, commandError(path + ": " + err.Error())
	}
	return envFileChange{content: content}, nil
}

// parseServerEnvFile validates every line against shared/serverenv and returns the normalized file: one KEY=VALUE per
// line, sorted, without comments or quotes (so docker --env-file reads exactly what systemd would).
func parseServerEnvFile(text string) ([]byte, error) {
	values := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", i+1)
		}
		if err := checkServerEnvName(key); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if _, dup := values[key]; dup {
			return nil, fmt.Errorf("line %d: %s is set twice", i+1, key)
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) >= 0 {
			return nil, fmt.Errorf("line %d: the value of %s has a control character", i+1, key)
		}
		values[key] = value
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
	return []byte(out.String()), nil
}

func checkServerEnvName(key string) error {
	if serverenv.Allowed(key) {
		return nil
	}
	switch {
	case strings.HasSuffix(key, "_FILE") || strings.Contains(key, "SECRET") || strings.Contains(key, "TOKEN") || strings.HasSuffix(key, "_KEY") || strings.Contains(key, "DSN") || strings.Contains(key, "PASSWORD") || strings.Contains(key, "CREDENTIAL"):
		return fmt.Errorf("%s is a secret or a file path: pass secrets with pbh's own --*-file flags, never through this file", key)
	case strings.Contains(key, "STRIPE") || strings.Contains(key, "BILLING"):
		return fmt.Errorf("%s: pbh does not configure billing", key)
	case strings.HasPrefix(key, "PAPERBOAT_"):
		return fmt.Errorf("%s is not a setting this file accepts (unknown to the server, or one pbh must own)", key)
	}
	return fmt.Errorf("%s is not a PAPERBOAT_ setting", key)
}

func (e envFileChange) apply(dir string) error {
	path := containers.ServerEnvFile(dir)
	switch {
	case e.content != nil:
		return containers.WritePrivateFile(path, e.content)
	case e.remove:
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// result is the settings file's content after apply (nil: none), for checking a server before anything is written.
func (e envFileChange) result(dir string) []byte {
	switch {
	case e.content != nil:
		return e.content
	case e.remove:
		return nil
	}
	data, err := os.ReadFile(containers.ServerEnvFile(dir))
	if err != nil {
		return nil
	}
	return data
}
