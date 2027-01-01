package configsync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bmatcuk/doublestar/v4"
	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/jsonfile"
	"github.com/tailscale/hujson"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const SharedSourceConfigPath = wire.SharedFilePath

var ErrSourceConfigInvalid = errors.New("invalid config sync source configuration")
var ErrMachineNameUnavailable = errors.New("config sync shared file has [machine.<name>] sections but this machine's Paperboat name is not known yet; update pb on every machine and run pb config sync apply again")
var ErrConfigurationChanged = errors.New("config sync configuration changed; run pb config sync apply to approve the current files")

type RepositoryTarget struct {
	Repository string `json:"repository" required:"true" minLength:"1" maxLength:"253" doc:"The name of a connected config sync repository (pb config repository list)." examples:"[\"dotfiles\"]"`
	URL        string `json:"url,omitempty" maxLength:"4096" doc:"Where this machine reaches that repository when it is not the connected address, like a mounted folder; it never chooses another repository, and a GitHub repository has none." examples:"[\"/mnt/shared/dotfiles.git\"]"`
	Branch     string `json:"branch,omitempty" maxLength:"1024" doc:"The Git branch to sync; the repository's branch when left out." examples:"[\"main\"]"`
}
type SourceConfig struct {
	Schema           string                  `json:"$schema,omitempty" doc:"The address of this file's JSON Schema, so editors check and complete it; Paperboat ignores it." examples:"[\"https://example.test/config-sync.schema.json\"]"`
	OS               map[string]SourceConfig `json:"os,omitempty" keys:"^(linux|darwin|windows)$" doc:"Settings for one operating system, keyed linux, darwin or windows, overriding the file's top-level settings on that system; a section holds the same keys except os and machine." examples:"[{\"windows\": {\"paths\": {\"editor/settings.json\": {\"local_path\": \"%APPDATA%/editor/settings.json\"}}}}]"`
	Machine          map[string]SourceConfig `json:"machine,omitempty" keys:"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"Settings for one machine, keyed by its Paperboat name, overriding the os section; only in the repository's shared file, never in a machine's own file, and a section holds the same keys except os and machine." examples:"[{\"laptop\": {\"mode\": \"pull_only\"}}]"`
	Pull             *RepositoryTarget       `json:"pull,omitempty" doc:"The repository this machine pulls from." examples:"[{\"repository\": \"dotfiles\"}]"`
	Push             *RepositoryTarget       `json:"push,omitempty" doc:"The repository this machine pushes to; the pull repository when left out." examples:"[{\"repository\": \"dotfiles\", \"branch\": \"laptop\"}]"`
	Mode             *AssignmentMode         `json:"mode,omitempty" ref:"mode" doc:"Which way files move: pull_only, push_only or bidirectional." default:"\"bidirectional\"" examples:"[\"pull_only\"]"`
	AutomaticUpdates *bool                   `json:"automatic_updates,omitempty" default:"false" doc:"Whether changes found in the repository are applied without asking." examples:"[true]"`
	OnConflict       *wire.ConflictRule      `json:"on_conflict,omitempty" ref:"onConflict" doc:"What happens when a file differs on the machine and in the repository, also at the first sync: ask changes neither side until a person chooses, repository_wins writes the repository's version and keeps the machine's as a copy (pb config status says where); later changes still wait for approval unless automatic_updates is true." default:"\"ask\"" examples:"[\"repository_wins\"]"`
	Paths            map[string]RuleConfig   `json:"paths,omitempty" keys:"^[^\\\\\\x00]+$" doc:"The files and directories that sync, keyed by their path inside the repository (relative, with / separators, no .. and no Windows reserved names, like editor/settings.json); two paths may not contain one another." examples:"[{\"shell/zshrc\": {\"local_path\": \"~/.zshrc\", \"kind\": \"file\"}}]"`
}
type RuleConfig struct {
	LocalPath *string   `json:"local_path,omitempty" minLength:"1" maxLength:"4096" doc:"Where the path lives on this machine: absolute, or starting with ~ or %APPDATA%; destinations are never inferred." examples:"[\"~/.config/editor\", \"%APPDATA%/editor/settings.json\"]"`
	Kind      *string   `json:"kind,omitempty" ref:"kind" doc:"Whether the path is a single file or a directory tree." examples:"[\"directory\"]"`
	Include   *[]string `json:"include,omitempty" minLength:"1" maxLength:"1024" doc:"For a directory, the patterns of the files that sync (** matches across directories); patterns are relative, use / and contain no .." examples:"[[\"*.json\", \"snippets/**\"]]"`
	Exclude   *[]string `json:"exclude,omitempty" minLength:"1" maxLength:"1024" doc:"The patterns of files that never sync, with the same rules as include." examples:"[[\"**/*.tmp\", \"private/**\"]]"`
}
type SourceConfigLimits struct{ MaxBytes, MaxPaths, MaxPatternBytes int }

func DefaultSourceConfigLimits() SourceConfigLimits {
	return SourceConfigLimits{MaxBytes: 256 << 10, MaxPaths: wire.MaxPathRules, MaxPatternBytes: 1024}
}

type EffectiveConfig struct {
	Pull, Push       *RepositoryTarget
	Mode             AssignmentMode
	AutomaticUpdates bool
	RepositoryWins   bool // on_conflict
	PathRules        []PathRule
	Revision         string
}

// LoadSourceConfig treats only absence as an empty source. A present invalid,
// linked or unreadable source never falls back to another source.
func LoadSourceConfig(path string, limits SourceConfigLimits) (SourceConfig, error) {
	if !canonicalAbsolutePath(path) {
		return SourceConfig{}, ErrSourceConfigInvalid
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return SourceConfig{}, nil
	} else if err != nil {
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	if err := checkSafeAbsolutePath(path); err != nil {
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	if info.Size() > int64(limits.MaxBytes) {
		return SourceConfig{}, sourceConfigTooLarge(info.Size(), limits)
	}
	data, _, err := secureReadFile(path, int64(limits.MaxBytes))
	if err != nil {
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	return ParseSourceConfig(data, limits)
}
func sourceConfigTooLarge(size int64, limits SourceConfigLimits) error {
	return fmt.Errorf("%w: it is %d bytes; at most %d", ErrSourceConfigInvalid, size, limits.MaxBytes)
}
func ParseSourceConfig(data []byte, limits SourceConfigLimits) (SourceConfig, error) {
	if limits.MaxBytes < 1 || limits.MaxPaths < 1 || limits.MaxPatternBytes < 1 {
		return SourceConfig{}, ErrSourceConfigInvalid
	}
	if len(data) > limits.MaxBytes {
		return SourceConfig{}, sourceConfigTooLarge(int64(len(data)), limits)
	}
	value, err := hujson.Parse(bytes.Clone(data)) // Standardize blanks comments in the buffer it is given
	if err != nil {
		if _, emptyErr := hujson.Parse(append(data[:len(data):len(data)], "\n{}"...)); emptyErr == nil {
			return SourceConfig{}, nil // only comments: nothing is configured
		}
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	loc := jsonfile.Locate(data, value)
	if len(loc.Duplicates) > 0 {
		twice := loc.Duplicates[0]
		line, col := loc.LineCol(twice.Offset)
		return SourceConfig{}, fmt.Errorf("%w: line %d, column %d: %q appears more than once", ErrSourceConfigInvalid, line, col, twice.Path[len(twice.Path)-1])
	}
	value.Standardize() // the offsets stay
	standard := value.Pack()
	var raw any
	if err := json.Unmarshal(standard, &raw); err != nil {
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	var config SourceConfig
	// encoding/json matches keys without regard to case; the file's keys are exact.
	err = checkShape(raw, reflect.TypeOf(config), nil)
	decodeErr := json.Unmarshal(standard, &config)
	if err == nil {
		err = decodeErr
	}
	if err == nil {
		err = validateSourceConfig(config, limits, nil)
	}
	var wrong *sourceProblem
	if errors.As(err, &wrong) {
		wrong.cause = decodeErr
		line, col, valueCol := loc.Key(wrong.path)
		if !wrong.onKey && valueCol > 0 {
			col = valueCol
		}
		return SourceConfig{}, fmt.Errorf("%w: line %d, column %d: %w", ErrSourceConfigInvalid, line, col, wrong)
	}
	if err != nil {
		return SourceConfig{}, fmt.Errorf("%w: %w", ErrSourceConfigInvalid, err)
	}
	return config, nil
}

// sourceProblem is what is wrong at a path of the file, with the key itself (onKey) or its value.
type sourceProblem struct {
	path    []string
	onKey   bool
	message string
	cause   error // what the decoder says of it, for telemetry
}

func (p *sourceProblem) Error() string { return p.message }

func (p *sourceProblem) Unwrap() error {
	if p.cause != nil {
		return p.cause
	}
	return ErrSourceConfigInvalid
}

func child(path []string, keys ...string) []string { return append(slices.Clone(path), keys...) }

func badKey(path []string, format string, args ...any) error {
	return &sourceProblem{path: path, onKey: true, message: fmt.Sprintf(format, args...)}
}

func badValue(path []string, format string, args ...any) error {
	return &sourceProblem{path: path, message: fmt.Sprintf(format, args...)}
}

// checkShape refuses a value of another type than t, and an object key that is not a field of t, spelled exactly as its
// json tag.
func checkShape(value any, t reflect.Type, path []string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	what := "the file"
	if len(path) > 0 {
		what = strconv.Quote(path[len(path)-1])
	}
	if value == nil && len(path) > 0 {
		return badValue(path, "%s is null; leave the key out instead", what)
	}
	object, isObject := value.(map[string]any)
	number, isNumber := value.(float64)
	items, isList := value.([]any)
	_, isText := value.(string)
	_, isSwitch := value.(bool)
	switch kind := t.Kind(); {
	case kind == reflect.Bool && !isSwitch:
		return badValue(path, "%s must be true or false", what)
	case kind == reflect.Int && (!isNumber || number != math.Trunc(number)):
		return badValue(path, "%s must be a whole number", what)
	case kind == reflect.String && !isText:
		return badValue(path, "%s must be a string in quotes", what)
	case kind == reflect.Slice && !isList:
		return badValue(path, "%s must be a list: [ ... ]", what)
	case (kind == reflect.Struct || kind == reflect.Map) && !isObject:
		return badValue(path, "%s must be an object: { ... }", what)
	}
	switch t.Kind() {
	case reflect.Slice:
		for i, item := range items {
			if _, ok := item.(string); !ok {
				return badValue(child(path, strconv.Itoa(i)), "every item of %s must be a string in quotes", what)
			}
		}
	case reflect.Map:
		for _, key := range slices.Sorted(maps.Keys(object)) {
			if err := checkShape(object[key], t.Elem(), child(path, key)); err != nil {
				return err
			}
		}
	case reflect.Struct:
		fields, names := map[string]reflect.Type{}, []string{}
		for i := 0; i < t.NumField(); i++ {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
			fields[name], names = t.Field(i).Type, append(names, name)
		}
		for _, key := range slices.Sorted(maps.Keys(object)) {
			field, known := fields[key]
			if instead := sourceInstead[key]; !known && instead != "" {
				return badKey(child(path, key), "unknown key %q. %s", key, instead)
			}
			if !known {
				hint := ". Keys: " + strings.Join(names, ", ")
				if s := jsonfile.Suggest(key, names); s != "" {
					hint = fmt.Sprintf(". Did you mean %q?", s)
				}
				return badKey(child(path, key), "unknown key %q%s", key, hint)
			}
			if err := checkShape(object[key], field, child(path, key)); err != nil {
				return err
			}
		}
	}
	return nil
}

// sourceInstead is what to do about a key people may expect.
var sourceInstead = map[string]string{
	"repository_id": "Write the repository's name: \"repository\": \"dotfiles\"",
	"enabled":       "Remove it; `pb config unassign <machine>` stops config sync there",
	"version":       "Remove it; the file has one format",
}

// validateSourceConfig checks the values of the file, or of its section at path.
func validateSourceConfig(config SourceConfig, limits SourceConfigLimits, path []string) error {
	if config.Mode != nil && !config.Mode.Valid() {
		return badValue(child(path, "mode"), "%q is not a mode; use pull_only, push_only or bidirectional", *config.Mode)
	}
	if config.OnConflict != nil && !config.OnConflict.Valid() {
		return badValue(child(path, "on_conflict"), "%q is not possible; use ask or repository_wins", *config.OnConflict)
	}
	for _, target := range []struct {
		key string
		*RepositoryTarget
	}{{"pull", config.Pull}, {"push", config.Push}} {
		if target.RepositoryTarget == nil {
			continue
		}
		if err := validateTarget(*target.RepositoryTarget, child(path, target.key)); err != nil {
			return err
		}
	}
	if len(path) > 0 && (config.OS != nil || config.Machine != nil) {
		key := "os"
		if config.OS == nil {
			key = "machine"
		}
		return badKey(child(path, key), "%q stands only at the top of the file, not inside %q", key, path[0])
	}
	for _, platform := range slices.Sorted(maps.Keys(config.OS)) {
		at := child(path, "os", platform)
		if platform != "linux" && platform != "darwin" && platform != "windows" {
			return badKey(at, "%q is not an operating system; use linux, darwin (macOS) or windows", platform)
		}
		if err := validateSourceConfig(config.OS[platform], limits, at); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(config.Machine)) {
		at := child(path, "machine", name)
		if !validMachineName(name) {
			return badKey(at, "%q is not a machine's name: lowercase letters, digits and -, up to 63 characters", name)
		}
		if err := validateSourceConfig(config.Machine[name], limits, at); err != nil {
			return err
		}
	}
	path = child(path, "paths")
	if len(config.Paths) > limits.MaxPaths {
		return badValue(path, "\"paths\" has %d entries; at most %d. Sync a directory instead of its single files", len(config.Paths), limits.MaxPaths)
	}
	keys := slices.Sorted(maps.Keys(config.Paths))
	for i, name := range keys {
		if err := validatePath(name, config.Paths[name], limits, child(path, name)); err != nil {
			return err
		}
		for _, other := range keys[:i] {
			if pathsOverlapFold(name, other) {
				return badKey(child(path, name), "%q and %q contain one another; keep one of them", other, name)
			}
		}
	}
	return nil
}

func validateTarget(target RepositoryTarget, path []string) error {
	switch {
	case strings.TrimSpace(target.Repository) == "":
		return badValue(child(path, "repository"), "%q needs the name of a connected repository, like \"repository\": \"dotfiles\"", path[len(path)-1])
	case strings.HasPrefix(target.Repository, "#"):
		return badValue(child(path, "repository"), "a repository is named by its name, not by an ID")
	}
	for _, text := range []struct {
		key, value string
		limit      int
	}{{"repository", target.Repository, 253}, {"url", target.URL, 4096}, {"branch", target.Branch, 1024}} {
		if err := validateText(text.value, text.limit, child(path, text.key)); err != nil {
			return err
		}
	}
	return nil
}

func validateText(value string, limit int, path []string) error {
	if len(value) > limit || strings.ContainsAny(value, "\x00\r\n") {
		return badValue(path, "%q must be one line of at most %d characters", path[len(path)-1], limit)
	}
	return nil
}

func validatePath(name string, rule RuleConfig, limits SourceConfigLimits, path []string) error {
	if !safePortableRepositoryPath(name) {
		return badKey(path, "%q is not a path inside the repository: write it relative, with /, without .. and without a name Windows reserves, like \"editor/settings.json\"", name)
	}
	if manifestHardExcluded(name) {
		return badKey(path, "%q never syncs", name)
	}
	if rule.Kind != nil && *rule.Kind != "file" && *rule.Kind != "directory" {
		return badValue(child(path, "kind"), "%q is not a kind; use file or directory", *rule.Kind)
	}
	if rule.LocalPath != nil {
		if *rule.LocalPath == "" {
			return badValue(child(path, "local_path"), "\"local_path\" is empty; write where the path lives on the machine, like \"~/.zshrc\"")
		}
		if err := validateText(*rule.LocalPath, 4096, child(path, "local_path")); err != nil {
			return err
		}
	}
	for _, list := range []struct {
		key      string
		patterns *[]string
	}{{"include", rule.Include}, {"exclude", rule.Exclude}} {
		if list.patterns == nil {
			continue
		}
		for i, pattern := range *list.patterns {
			if !doublestar.ValidatePattern(pattern) || len(pattern) > limits.MaxPatternBytes || pattern == "" || strings.Contains(pattern, "\\") || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "..") {
				return badValue(child(path, list.key, strconv.Itoa(i)), "%q is not a pattern; write it relative, with /, without .. and like \"snippets/**\"", pattern)
			}
		}
	}
	return nil
}

// validMachineName accepts the syntax of a Paperboat machine name: lowercase
// letters, digits and hyphens, 1-63 characters, no leading or trailing hyphen.
func validMachineName(name string) bool {
	if name == "" || len(name) > 63 || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, character := range name {
		if character != '-' && (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

// MergeSourceConfigs layers the shared file and this machine's own file.
// machineName is this machine's Paperboat name; it selects the shared file's
// [machine.<name>] section and may be empty only when the file has none.
func MergeSourceConfigs(shared, machine SourceConfig, machineName string) (EffectiveConfig, error) {
	return MergeSourceConfigsForOS(shared, machine, runtime.GOOS, machineName)
}

// MergeAssignedConfigs is MergeSourceConfigs for what the server assigned. What a team's policy started nobody looks at
// before it is written, so it only pulls, updates by itself, and no destination may leave the home folder. A repository the
// team's connection reads (readOnly) is only pulled, whoever started it and whatever the files say.
func MergeAssignedConfigs(shared, machine SourceConfig, machineName, home string, teamPolicy, readOnly bool) (EffectiveConfig, error) {
	mode, automatic := ModePullOnly, true
	if teamPolicy || readOnly {
		machine.Mode = &mode
	}
	if !teamPolicy {
		return MergeSourceConfigs(shared, machine, machineName)
	}
	machine.AutomaticUpdates = &automatic
	effective, err := MergeSourceConfigs(shared, machine, machineName)
	if err != nil {
		return EffectiveConfig{}, err
	}
	for _, rule := range effective.PathRules {
		local, err := expandExplicitLocalPath(home, rule.LocalPath)
		if err != nil {
			return EffectiveConfig{}, &PathRuleError{rule.ID, "unsupported_destination"}
		}
		if !sameOrInsidePath(local, home) {
			return EffectiveConfig{}, &PathRuleError{rule.ID, "outside_home"}
		}
	}
	return effective, nil
}

// MergeSourceConfigsForOS layers, lowest to highest: shared, [os.<goos>],
// [machine.<machineName>], then the machine-local file.
func MergeSourceConfigsForOS(shared, machine SourceConfig, goos, machineName string) (EffectiveConfig, error) {
	limits := DefaultSourceConfigLimits()
	if err := validateSourceConfig(shared, limits, nil); err != nil {
		return EffectiveConfig{}, err
	}
	if err := validateSourceConfig(machine, limits, nil); err != nil {
		return EffectiveConfig{}, err
	}
	if len(machine.OS) > 0 || len(machine.Machine) > 0 {
		return EffectiveConfig{}, fmt.Errorf("%w: \"os\" and \"machine\" belong in the repository's shared file, not in a machine's own", ErrSourceConfigInvalid)
	}
	if machineName == "" && len(shared.Machine) > 0 {
		return EffectiveConfig{}, ErrMachineNameUnavailable
	}
	if machineName != "" && !validMachineName(machineName) {
		return EffectiveConfig{}, ErrSourceConfigInvalid
	}
	if goos != "linux" && goos != "darwin" && goos != "windows" {
		return EffectiveConfig{}, ErrSourceConfigInvalid
	}
	config := EffectiveConfig{Mode: ModeBidirectional, AutomaticUpdates: false, PathRules: []PathRule{}}
	rules := map[string]RuleConfig{}
	origins := map[string]string{}
	for _, layer := range []struct {
		source string
		config SourceConfig
	}{{"shared", shared}, {"os", shared.OS[goos]}, {"machine_section", shared.Machine[machineName]}, {"machine", machine}} {
		c := layer.config
		if c.Pull != nil {
			target := *c.Pull
			config.Pull = &target
		}
		if c.Push != nil {
			target := *c.Push
			config.Push = &target
		}
		if c.Mode != nil {
			config.Mode = *c.Mode
		}
		if c.AutomaticUpdates != nil {
			config.AutomaticUpdates = *c.AutomaticUpdates
		}
		if c.OnConflict != nil {
			config.RepositoryWins = *c.OnConflict == wire.ConflictRepositoryWins
		}
		for name, rule := range c.Paths {
			rules[name] = mergeRulePresence(rules[name], rule)
			origins[name] = layer.source
		}
	}
	if len(rules) > limits.MaxPaths {
		return EffectiveConfig{}, ErrSourceConfigInvalid
	}
	for name, rule := range rules {
		if rule.LocalPath == nil || rule.Kind == nil {
			return EffectiveConfig{}, fmt.Errorf("%w: the path %q needs \"local_path\" and \"kind\"", ErrSourceConfigInvalid, name)
		}
		pathRule := PathRule{ID: origins[name] + ":" + name, Source: origins[name], RepositoryPath: name, LocalPath: *rule.LocalPath, Kind: *rule.Kind, Include: []string{}, Exclude: []string{}}
		if rule.Include != nil {
			pathRule.Include = append(pathRule.Include, (*rule.Include)...)
		}
		if rule.Exclude != nil {
			pathRule.Exclude = append(pathRule.Exclude, (*rule.Exclude)...)
		}
		if pathRule.Kind == "file" && len(pathRule.Include)+len(pathRule.Exclude) > 0 {
			return EffectiveConfig{}, fmt.Errorf("%w: the path %q is a file, so it takes no \"include\" or \"exclude\"", ErrSourceConfigInvalid, name)
		}
		config.PathRules = append(config.PathRules, pathRule)
	}
	sort.Slice(config.PathRules, func(i, j int) bool { return config.PathRules[i].RepositoryPath < config.PathRules[j].RepositoryPath })
	config.Revision = EffectiveConfigRevision(config)
	return config, nil
}
func mergeRulePresence(base, override RuleConfig) RuleConfig {
	if override.LocalPath != nil {
		base.LocalPath = override.LocalPath
	}
	if override.Kind != nil {
		base.Kind = override.Kind
	}
	if override.Include != nil {
		base.Include = override.Include
	}
	if override.Exclude != nil {
		base.Exclude = override.Exclude
	}
	return base
}
func ProjectionRevision(mode AssignmentMode, automatic bool, rules []PathRule) string {
	copyRules := append([]PathRule{}, rules...)
	sort.Slice(copyRules, func(i, j int) bool { return copyRules[i].RepositoryPath < copyRules[j].RepositoryPath })
	for i := range copyRules {
		copyRules[i].ID = ""
		if copyRules[i].Include == nil {
			copyRules[i].Include = []string{}
		}
		if copyRules[i].Exclude == nil {
			copyRules[i].Exclude = []string{}
		}
	}
	data, _ := json.Marshal(struct {
		Mode      AssignmentMode
		Automatic bool
		Rules     []PathRule
	}{mode, automatic, copyRules})
	return hashSnapshotBytes(data)
}
func ResolveEffectiveConfig(home string, config EffectiveConfig) (*PathMapping, error) {
	return ResolvePathRules(home, config.PathRules)
}
func (c EffectiveConfig) Manifest() Manifest {
	roots := make([]ManifestRoot, 0, len(c.PathRules))
	for _, rule := range c.PathRules {
		roots = append(roots, ManifestRoot{Path: rule.RepositoryPath, Directory: rule.Kind == "directory"})
	}
	return Manifest{Revision: c.Revision, Roots: roots}
}
func LoadSharedSourceConfig(repositoryRoot string, limits SourceConfigLimits) (SourceConfig, error) {
	return LoadSourceConfig(filepath.Join(repositoryRoot, filepath.FromSlash(SharedSourceConfigPath)), limits)
}

func EffectiveConfigRevision(config EffectiveConfig) string {
	data, _ := json.Marshal(struct {
		Projection string
		Pull, Push *RepositoryTarget
		// Left out while it asks.
		RepositoryWins bool `json:",omitempty"`
	}{ProjectionRevision(config.Mode, config.AutomaticUpdates, config.PathRules), config.Pull, config.Push, config.RepositoryWins})
	return hashSnapshotBytes(data)
}
