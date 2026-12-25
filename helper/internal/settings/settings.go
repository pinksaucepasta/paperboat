// Package settings reads and writes the one settings file of a self-hosted Paperboat (installation.SettingsFile):
// KEY=VALUE lines with # comments, owner-only. A change keeps every other line and comment as the owner wrote it.
package settings

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const maxFileBytes = 1 << 20

var namePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

type line struct {
	text, name, value string // name is "" for a comment or an empty line
}

// File is the parsed file.
type File struct{ lines []line }

// Setting is one KEY=VALUE line and where it stands.
type Setting struct {
	Name, Value string
	Line        int
}

// Parse reads the file's text. A name given twice is refused, also as NAME and NAME_FILE.
func Parse(text string) (*File, error) {
	f, seen := &File{}, map[string]bool{}
	for i, raw := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			f.lines = append(f.lines, line{text: raw})
			continue
		}
		name, value, ok := strings.Cut(trimmed, "=")
		name = strings.TrimSpace(name)
		if !ok || !namePattern.MatchString(name) {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", i+1)
		}
		value = unquote(strings.TrimSpace(value))
		if !printable(value) {
			return nil, fmt.Errorf("line %d: the value of %s has a control character", i+1, name)
		}
		base := strings.TrimSuffix(name, "_FILE")
		if seen[base] {
			return nil, fmt.Errorf("line %d: %s is set twice", i+1, base)
		}
		seen[base] = true
		f.lines = append(f.lines, line{text: raw, name: name, value: value})
	}
	return f, nil
}

func unquote(value string) string {
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		return value[1 : len(value)-1]
	}
	return value
}

func printable(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) < 0
}

// All are the settings in the file's order.
func (f *File) All() []Setting {
	var all []Setting
	for i, l := range f.lines {
		if l.name != "" {
			all = append(all, Setting{Name: l.name, Value: l.value, Line: i + 1})
		}
	}
	return all
}

// Get is the value written for exactly name, "" without one.
func (f *File) Get(name string) string {
	for _, l := range f.lines {
		if l.name == name {
			return l.value
		}
	}
	return ""
}

// Value is the setting name, given as NAME=value or as NAME_FILE=path.
func (f *File) Value(name string) (string, error) {
	if path := f.Get(name + "_FILE"); path != "" {
		data, err := ReadBounded(path)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	return f.Get(name), nil
}

// Set writes name in its present place, or at the end; an empty value removes it. It replaces NAME_FILE too.
func (f *File) Set(name, value string) error {
	base := strings.TrimSuffix(name, "_FILE")
	if !namePattern.MatchString(name) || !printable(value) {
		return fmt.Errorf("the value of %s cannot be written as one line", name)
	}
	next := line{name: name, value: value, text: name + "=" + value}
	if unquote(strings.TrimSpace(value)) != value {
		next.text = name + `="` + value + `"`
	}
	for i, l := range f.lines {
		if l.name == "" || strings.TrimSuffix(l.name, "_FILE") != base {
			continue
		}
		if value == "" {
			f.lines = append(f.lines[:i], f.lines[i+1:]...)
		} else {
			f.lines[i] = next
		}
		return nil
	}
	if value != "" {
		f.lines = append(f.lines, next)
	}
	return nil
}

// Text is the whole file.
func (f *File) Text() string {
	var out strings.Builder
	for _, l := range f.lines {
		out.WriteString(l.text + "\n")
	}
	return out.String()
}

// Load reads the file at path. It must be private to its owner: it holds secrets.
func Load(path string) (*File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s holds secrets: it must be a regular file only its owner can read (chmod 600 %s)", path, path)
	}
	data, err := ReadBounded(path)
	if err != nil {
		return nil, err
	}
	f, err := Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// Save replaces the file at path whole, owner-only.
func (f *File) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(f.Text())
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ReadBounded reads a regular file of at most 1 MiB.
func ReadBounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return nil, fmt.Errorf("%s must be a regular file of at most 1 MiB", path)
	}
	return io.ReadAll(io.LimitReader(file, maxFileBytes))
}
