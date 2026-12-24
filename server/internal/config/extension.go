package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Extension holds the settings of code the core does not contain (server/ee). They live in the same file and
// environment as the core's, under their own names, and are written with them (MarshalJSON).
type Extension interface {
	// Load reads the settings: file is the configuration file, nil without one.
	Load(file []byte, env Env) error
	// Validate checks them together with the core's.
	Validate(Config) error
	// Redacted is a copy that is safe to print.
	Redacted() Extension
}

// Env reads settings from the process environment.
type Env struct {
	Lookup   func(string) (string, bool)
	ReadFile func(string) ([]byte, error)
}

// String sets target when name is set.
func (e Env) String(name string, target *string) {
	if v, ok := e.Lookup(name); ok {
		*target = v
	}
}

// Secret sets target from name, or from the file name_FILE names.
func (e Env) Secret(name string, target *string) error {
	e.String(name, target)
	if path, ok := e.Lookup(name + "_FILE"); ok {
		b, err := e.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", name+"_FILE", err)
		}
		*target = strings.TrimSpace(string(b))
	}
	return nil
}

// MarshalJSON writes the core's settings and the extension's as one document: what a configuration file holds, and
// what an enrolled server node receives.
func (c Config) MarshalJSON() ([]byte, error) {
	type core Config
	settings, err := json.Marshal(core(c))
	if err != nil || c.Extension == nil {
		return settings, err
	}
	more, err := json.Marshal(c.Extension)
	if err != nil {
		return nil, err
	}
	return mergeObjects(settings, more)
}

// mergeObjects adds the members of the JSON object more to into; objects both hold are merged.
func mergeObjects(into, more json.RawMessage) (json.RawMessage, error) {
	var a, b map[string]json.RawMessage
	if err := json.Unmarshal(into, &a); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(more, &b); err != nil {
		return nil, err
	}
	for name, value := range b {
		if held, ok := a[name]; ok && len(held) > 0 && held[0] == '{' {
			merged, err := mergeObjects(held, value)
			if err != nil {
				return nil, err
			}
			value = merged
		}
		a[name] = value
	}
	return json.Marshal(a)
}
