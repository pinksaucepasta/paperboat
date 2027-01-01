// Package preferences loads and saves a person's own pb settings, such as columns and panels.
package preferences

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/tuilook"
)

const maxFileBytes = 128 << 10

type Shortcut struct {
	Command []string `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type TUI struct {
	Theme        string              `json:"theme,omitempty"`
	Accent       string              `json:"accent,omitempty"`
	Density      string              `json:"density,omitempty"`
	Mouse        string              `json:"mouse,omitempty"`
	Keys         map[string]string   `json:"keys,omitempty"`
	HomeOrder    []string            `json:"home_order,omitempty"`
	HomeHidden   []string            `json:"home_hidden,omitempty"`
	Favorites    []string            `json:"favorites,omitempty"`
	Columns      map[string][]string `json:"columns,omitempty"`
	TunnelPanels []string            `json:"tunnel_panels"`
}

type Document struct {
	Version   int                          `json:"version"`
	Shortcuts map[string]Shortcut          `json:"shortcuts,omitempty"`
	Defaults  map[string]map[string]string `json:"defaults,omitempty"`
	TUI       TUI                          `json:"tui,omitempty"`
}

func Default() Document {
	return Document{Version: 1, TUI: TUI{
		Theme: "terminal", Density: "comfortable", Mouse: "on",
		Keys:         map[string]string{"up": "up", "down": "down", "select": "enter", "back": "esc", "tunnel_open": "o", "tunnel_background": "b", "tunnel_permanent": "t", "tunnel_stop": "s"},
		Columns:      map[string][]string{"machines": {"status", "platform"}, "sessions": {"machine", "state"}},
		TunnelPanels: []string{"target", "access", "expiry", "domains"},
	}}
}

var homeIDs = []string{"sessions", "machines", "share", "send", "services", "exit-node", "all-sessions", "environment-variables", "transfers", "inbox", "team", "doctor", "settings"}
var columnIDs = map[string][]string{"machines": {"status", "platform", "id"}, "sessions": {"machine", "state", "id"}}
var tunnelPanelIDs = []string{"target", "access", "expiry", "domains"}

func ColumnIDs(resource string) []string { return slices.Clone(columnIDs[resource]) }
func TunnelPanelIDs() []string           { return slices.Clone(tunnelPanelIDs) }

func Effective(doc Document) Document {
	result := Clone(doc)
	defaults := Default()
	if result.TUI.Theme == "" {
		result.TUI.Theme = defaults.TUI.Theme
	}
	if result.TUI.Density == "" {
		result.TUI.Density = defaults.TUI.Density
	}
	if result.TUI.Mouse == "" {
		result.TUI.Mouse = defaults.TUI.Mouse
	}
	if result.TUI.Keys == nil {
		result.TUI.Keys = defaults.TUI.Keys
	} else {
		for k, v := range defaults.TUI.Keys {
			if _, ok := result.TUI.Keys[k]; !ok {
				result.TUI.Keys[k] = v
			}
		}
	}
	if result.TUI.Columns == nil {
		result.TUI.Columns = defaults.TUI.Columns
	} else {
		for k, v := range defaults.TUI.Columns {
			if _, ok := result.TUI.Columns[k]; !ok {
				result.TUI.Columns[k] = v
			}
		}
	}
	if result.TUI.TunnelPanels == nil {
		result.TUI.TunnelPanels = defaults.TUI.TunnelPanels
	}
	return result
}

func Path(configPath string) (string, error) {
	if configPath == "" {
		var err error
		configPath, err = config.DefaultPath()
		if err != nil {
			return "", err
		}
	}
	configPath = strings.TrimSuffix(configPath, ".json")
	return configPath + ".preferences.json", nil
}

var ErrInvalid = errors.New("preferences are invalid")

// InvalidError marks validation of local preferences; its cause is retained
// for diagnostics, but may contain user-authored values and is never prose.
type InvalidError struct{ cause error }

func (*InvalidError) Error() string {
	return "Preferences are invalid. Run `pb config customize reset`, or retry with --no-customization."
}
func (e *InvalidError) Unwrap() error      { return e.cause }
func (*InvalidError) Is(target error) bool { return target == ErrInvalid }

func Load(path string) (document Document, resultErr error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Windows also reports a missing path when an existing parent is a
		// regular file. That is a storage failure, rather than first use.
		parent, parentErr := os.Stat(filepath.Dir(path))
		if parentErr == nil && !parent.IsDir() {
			return Document{}, fmt.Errorf("read preferences: %w", err)
		}
		if parentErr != nil && !errors.Is(parentErr, os.ErrNotExist) {
			return Document{}, fmt.Errorf("read preferences directory: %w", parentErr)
		}
		return Default(), nil
	}
	if err != nil {
		return Document{}, fmt.Errorf("read preferences: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return Document{}, &InvalidError{cause: errors.New("preferences file must be a regular file no larger than 128 KiB")}
	}
	f, err := os.Open(path)
	if err != nil {
		return Document{}, fmt.Errorf("read preferences: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			resultErr = errors.Join(resultErr, closeErr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return Document{}, fmt.Errorf("read preferences: %w", err)
	}
	if len(data) > maxFileBytes {
		return Document{}, &InvalidError{cause: errors.New("preferences exceed the 128 KiB limit")}
	}
	var doc Document
	decoder := json.NewDecoder(bytes.NewReader(data))
	// A file this or another release wrote: fields it does not know are ignored, so an update or a rollback still loads it.
	if err := decoder.Decode(&doc); err != nil {
		return Document{}, &InvalidError{cause: err}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			err = errors.New("trailing JSON value")
		}
		return Document{}, &InvalidError{cause: err}
	}
	if err := Validate(doc); err != nil {
		if doc.Version != 1 {
			return Document{}, &InvalidError{cause: err}
		}
		// The error comes with what can still be used, for callers that must go on.
		return Effective(usable(doc)), &InvalidError{cause: err}
	}
	return Effective(doc), nil
}

// usable keeps each value of doc that Validate takes; every other one stays at its default.
func usable(doc Document) Document {
	result := Document{Version: 1}
	try := func(change func(*Document)) {
		next := Clone(result)
		change(&next)
		if Validate(next) == nil {
			result = next
		}
	}
	for name, shortcut := range doc.Shortcuts {
		try(func(d *Document) {
			if d.Shortcuts == nil {
				d.Shortcuts = map[string]Shortcut{}
			}
			d.Shortcuts[name] = shortcut
		})
	}
	for command, flags := range doc.Defaults {
		try(func(d *Document) {
			if d.Defaults == nil {
				d.Defaults = map[string]map[string]string{}
			}
			d.Defaults[command] = flags
		})
	}
	try(func(d *Document) { d.TUI.Theme = doc.TUI.Theme })
	try(func(d *Document) { d.TUI.Accent = doc.TUI.Accent })
	try(func(d *Document) { d.TUI.Density = doc.TUI.Density })
	try(func(d *Document) { d.TUI.Mouse = doc.TUI.Mouse })
	for action, key := range doc.TUI.Keys {
		try(func(d *Document) {
			if d.TUI.Keys == nil {
				d.TUI.Keys = map[string]string{}
			}
			d.TUI.Keys[action] = key
		})
	}
	for _, id := range doc.TUI.HomeOrder {
		try(func(d *Document) { d.TUI.HomeOrder = append(d.TUI.HomeOrder, id) })
	}
	for _, id := range doc.TUI.HomeHidden {
		try(func(d *Document) { d.TUI.HomeHidden = append(d.TUI.HomeHidden, id) })
	}
	for _, name := range doc.TUI.Favorites {
		try(func(d *Document) { d.TUI.Favorites = append(d.TUI.Favorites, name) })
	}
	for table, columns := range doc.TUI.Columns {
		set := func(d *Document, values []string) {
			if d.TUI.Columns == nil {
				d.TUI.Columns = map[string][]string{}
			}
			d.TUI.Columns[table] = values
		}
		try(func(d *Document) { set(d, []string{}) })
		for _, column := range columns {
			try(func(d *Document) { set(d, append(d.TUI.Columns[table], column)) })
		}
	}
	if doc.TUI.TunnelPanels != nil {
		result.TUI.TunnelPanels = []string{}
		for _, panel := range doc.TUI.TunnelPanels {
			try(func(d *Document) { d.TUI.TunnelPanels = append(d.TUI.TunnelPanels, panel) })
		}
	}
	return result
}

func encoded(doc Document) ([]byte, error) {
	if err := Validate(doc); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil || len(data)+1 > maxFileBytes {
		return nil, errors.New("preferences exceed the 128 KiB limit")
	}
	data = append(data, '\n')
	return data, nil
}

func write(path string, data []byte) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0600, OwnerUID: -1, OwnerGID: -1})
}

var namePattern = lazyre.New(`^[a-z][a-z0-9_-]{0,63}$`)
var hexColor = lazyre.New(`^#[0-9A-Fa-f]{6}$`)
var argumentTemplate = lazyre.New(`\{(args|[1-9][0-9]*)\}`)
var ErrChanged = errors.New("preferences changed since they were loaded")
var ErrBusy = errors.New("preferences are being edited by another process")

func Revision(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect preferences revision: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return "", errors.New("preferences revision requires a regular file no larger than 128 KiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read preferences revision: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read preferences revision: %w", err)
	}
	if len(data) > maxFileBytes {
		return "", errors.New("preferences exceed the 128 KiB limit")
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
}

func SaveIfUnchanged(path string, doc Document, revision string) error {
	data, err := encoded(doc)
	if err != nil {
		return err
	}
	path, unlock, err := lockPreferences(path)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := Revision(path)
	if err != nil {
		return err
	}
	if current != revision {
		return ErrChanged
	}
	return write(path, data)
}

func Validate(doc Document) error {
	if doc.Version != 1 {
		return errors.New("preferences version must be 1")
	}
	if len(doc.Shortcuts) > 64 || len(doc.Defaults) > 64 {
		return errors.New("preferences contain too many shortcuts or command defaults")
	}
	for name, shortcut := range doc.Shortcuts {
		if !namePattern.MatchString(name) || len(shortcut.Command) == 0 || len(shortcut.Command)+len(shortcut.Args) > 64 {
			return fmt.Errorf("shortcut %q is invalid", name)
		}
		for _, value := range shortcut.Command {
			if value == "" {
				return fmt.Errorf("shortcut %q contains an empty command word", name)
			}
		}
		for _, value := range append(append([]string{}, shortcut.Command...), shortcut.Args...) {
			if len(value) > 1024 {
				return fmt.Errorf("shortcut %q contains an invalid argument", name)
			}
		}
		argsTokens := 0
		for _, value := range shortcut.Args {
			matches := argumentTemplate.FindAllString(value, -1)
			if strings.ContainsAny(argumentTemplate.ReplaceAllString(value, ""), "{}") {
				return fmt.Errorf("shortcut %q has a malformed template", name)
			}
			for _, token := range matches {
				key := token[1 : len(token)-1]
				if key == "args" {
					if value != "{args}" {
						return fmt.Errorf("shortcut %q must use {args} as a whole argument", name)
					}
					argsTokens++
				} else if n, _ := strconv.Atoi(key); n > 64 {
					return fmt.Errorf("shortcut %q argument template exceeds the limit", name)
				}
			}
		}
		if argsTokens > 1 {
			return fmt.Errorf("shortcut %q repeats {args}", name)
		}
	}
	for command, flags := range doc.Defaults {
		if strings.TrimSpace(command) != command || command == "" || len(command) > 1024 || len(flags) > 32 {
			return errors.New("command defaults are invalid")
		}
		for flag, value := range flags {
			if !namePattern.MatchString(flag) || len(value) > 1024 {
				return fmt.Errorf("defaults for %q are invalid", command)
			}
		}
	}
	if !slices.Contains([]string{"", "terminal", "dark", "light", "mono"}, doc.TUI.Theme) {
		return errors.New("tui theme is invalid")
	}
	accent, accentErr := strconv.Atoi(doc.TUI.Accent)
	if doc.TUI.Accent != "" && !hexColor.MatchString(doc.TUI.Accent) && (accentErr != nil || accent < 0 || accent > 255 || strconv.Itoa(accent) != doc.TUI.Accent) {
		return errors.New("tui accent is invalid")
	}
	if !slices.Contains([]string{"", "comfortable", "compact"}, doc.TUI.Density) {
		return errors.New("tui density is invalid")
	}
	if !slices.Contains([]string{"", "on", "off"}, doc.TUI.Mouse) {
		return errors.New("tui mouse is invalid")
	}
	if err := validateTUI(Effective(doc)); err != nil {
		return err
	}
	return nil
}

func validateTUI(doc Document) error {
	home := map[string]bool{}
	for _, id := range homeIDs {
		home[id] = true
	}
	for _, values := range [][]string{doc.TUI.HomeOrder, doc.TUI.HomeHidden} {
		seen := map[string]bool{}
		for _, v := range values {
			if !home[v] {
				return fmt.Errorf("unknown home item %q", v)
			}
			if seen[v] {
				return fmt.Errorf("home item %q is repeated", v)
			}
			seen[v] = true
		}
	}
	for _, v := range doc.TUI.HomeHidden {
		if v == "settings" {
			return fmt.Errorf("home item %q cannot be hidden", v)
		}
	}
	seenFavorites := map[string]bool{}
	for _, v := range doc.TUI.Favorites {
		if _, ok := doc.Shortcuts[v]; !ok {
			return fmt.Errorf("favorite %q is not a shortcut", v)
		}
		if seenFavorites[v] {
			return fmt.Errorf("favorite %q is repeated", v)
		}
		seenFavorites[v] = true
	}
	allowedColumns := map[string]map[string]bool{}
	for resource, ids := range columnIDs {
		allowedColumns[resource] = map[string]bool{}
		for _, id := range ids {
			allowedColumns[resource][id] = true
		}
	}
	for table, values := range doc.TUI.Columns {
		allowed, ok := allowedColumns[table]
		if !ok {
			return fmt.Errorf("unknown column group %q", table)
		}
		seen := map[string]bool{}
		for _, v := range values {
			if !allowed[v] {
				return fmt.Errorf("unknown %s column %q", table, v)
			}
			if seen[v] {
				return fmt.Errorf("%s column %q is repeated", table, v)
			}
			seen[v] = true
		}
	}
	seenPanels := map[string]bool{}
	for _, v := range doc.TUI.TunnelPanels {
		if !slices.Contains(tunnelPanelIDs, v) {
			return fmt.Errorf("unknown tunnel panel %q", v)
		}
		if seenPanels[v] {
			return fmt.Errorf("tunnel panel %q is repeated", v)
		}
		seenPanels[v] = true
	}
	actions := map[string]bool{"up": true, "down": true, "select": true, "back": true, "tunnel_open": true, "tunnel_background": true, "tunnel_permanent": true, "tunnel_stop": true}
	used := map[string]string{"enter": "select", "esc": "back", "ctrl+c": "quit", "ctrl+e": "environment", "ctrl+f": "favorites", "ctrl+k": "up", "ctrl+n": "down", "up": "up", "down": "down"}
	for action, key := range doc.TUI.Keys {
		if !actions[action] || !validKey(key, strings.HasPrefix(action, "tunnel_")) {
			return fmt.Errorf("invalid key binding for %q", action)
		}
		if prior, ok := used[key]; ok && prior != action {
			return fmt.Errorf("key binding conflicts with %q", prior)
		}
		used[key] = action
	}
	return nil
}

func validKey(key string, printable bool) bool {
	if slices.Contains([]string{"enter", "esc", "ctrl+c", "up", "down", "left", "right", "pgup", "pgdown", "home", "end"}, key) || regexp.MustCompile(`^(ctrl|alt)\+([a-z0-9]|up|down|left|right)$`).MatchString(key) || regexp.MustCompile(`^f([1-9]|1[0-2])$`).MatchString(key) {
		return true
	}
	return printable && len([]rune(key)) == 1 && key[0] >= 0x21 && key[0] <= 0x7e
}

func Clone(doc Document) Document {
	data, _ := json.Marshal(doc)
	var out Document
	_ = json.Unmarshal(data, &out)
	return out
}

type contextKey struct{}

func WithContext(ctx context.Context, doc Document) context.Context {
	doc = Effective(doc)
	// The question boxes (shared/selector, shared/prompt) read their look from tuilook.
	ctx = tuilook.WithContext(ctx, lookOf(doc.TUI))
	return context.WithValue(ctx, contextKey{}, doc)
}
func lookOf(tui TUI) tuilook.Look {
	return tuilook.Look{Theme: tui.Theme, Accent: tui.Accent, Density: tui.Density, Mouse: tui.Mouse, Keys: tui.Keys}
}
func FromContext(ctx context.Context) Document {
	if ctx != nil {
		if doc, ok := ctx.Value(contextKey{}).(Document); ok {
			return Effective(doc)
		}
	}
	return Default()
}
