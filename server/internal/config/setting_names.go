package config

import (
	"slices"
	"strings"
)

// notForTheSettingsFile are names only tests, development and other commands use.
var notForTheSettingsFile = []string{
	"PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS", "PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL", "PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE",
	"PAPERBOAT_RECEIPT_EMAIL_ENDPOINT", "PAPERBOAT_SENTRY_ISSUE_URL",
	"PAPERBOAT_REGIONAL_DOMAIN", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS", // enroll-node writes them into a node's own configuration
}

// SettingNames are the names a server reads from its environment, which pbh takes from the one settings file.
type SettingNames struct {
	Plain   []string `json:"plain"`
	Secrets []string `json:"secrets"` // each also as NAME_FILE
}

// Names lists what this build reads: it loads the configuration from an empty environment and notes every name asked for, so
// the list is the code itself.
func Names(extension Extension) (SettingNames, error) {
	asked := map[string]bool{}
	env := Env{
		Lookup:   func(name string) (string, bool) { asked[name] = true; return "", false },
		ReadFile: func(string) ([]byte, error) { return nil, nil },
	}
	cfg := Default()
	if err := overlayEnv(&cfg, env.Lookup, env.ReadFile); err != nil {
		return SettingNames{}, err
	}
	if extension != nil {
		if err := extension.Load(nil, env); err != nil {
			return SettingNames{}, err
		}
	}
	names := SettingNames{Plain: []string{}, Secrets: []string{}}
	for name := range asked {
		if strings.HasSuffix(name, "_FILE") || slices.Contains(notForTheSettingsFile, name) {
			continue
		}
		if asked[name+"_FILE"] {
			names.Secrets = append(names.Secrets, name)
		} else {
			names.Plain = append(names.Plain, name)
		}
	}
	slices.Sort(names.Plain)
	slices.Sort(names.Secrets)
	return names, nil
}
