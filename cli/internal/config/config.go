// Package config loads paperboat configuration and credential profiles. Everything that could reasonably
// change is data-driven here — nothing about endpoints, limits, agents, or
// machine catalogs are hardcoded in command logic.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// EnvConfigPath overrides the config file location when set.
const EnvConfigPath = "PAPERBOAT_CONFIG"

// FilePasteConfig controls local file-paste detection. All fields are tunable so
// behavior can change without rebuilding the binary.
type FilePasteConfig struct {
	// WatchDirs are directories terminals write temporary files into on paste.
	// Absolute paths, or "~"-prefixed for the home dir.
	WatchDirs []string `json:"watch_dirs,omitempty"`
	// TempFilePatterns optionally restrict terminal-created file names. Patterns
	// use filepath glob syntax and may match a basename or normalized full path.
	TempFilePatterns []string `json:"temp_file_patterns,omitempty"`
	// MaxQueuedInputBytes bounds local input held behind a file transfer.
	MaxQueuedInputBytes int `json:"max_queued_input_bytes,omitempty"`
}

const DefaultMaxQueuedInputBytes = 1024 * 1024

const MaxFavorites = 5

var ErrFavoriteLimit = errors.New("favorite limit reached")

type Favorite struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Config is the on-disk CLI configuration.
type Config struct {
	// ServerURL is the paperboat-server base URL. It is required for production commands.
	ServerURL string `json:"server_url,omitempty"`
	// Route asks the server to answer from a named release during a rollout ("next"); empty is the default.
	// Every request of the CLI and the daemon carries it (shared/httptransport). Set with `pb config set route`.
	Route     string     `json:"route,omitempty"`
	Favorites []Favorite `json:"favorites,omitempty"`
	Auth      AuthConfig `json:"auth,omitempty"`
	// FilePaste configures generic file-paste detection.
	FilePaste FilePasteConfig `json:"file_paste,omitempty"`
	// Connect tunes the pre-connect broker + readiness polling.
	Connect ConnectConfig `json:"connect,omitempty"`
	// Diagnostics controls the local metadata-only event log.
	Diagnostics DiagnosticsConfig `json:"diagnostics,omitempty"`
	// StatusBar controls the local terminal status line during interactive sessions.
	StatusBar StatusBarConfig `json:"status_bar,omitempty"`
	// AgentSkill is "off" when pb must not keep its skill in the AI agents' folders (internal/agentskill). Set with
	// `pb config set agent-skill`.
	AgentSkill string `json:"agent_skill,omitempty"`
	// ClaudeConfigDirs are the CLAUDE_CONFIG_DIRs pb commands saw in the person's shells (one for each Claude account), the
	// newest last, for the service, which has no such variable: the skill goes there too.
	ClaudeConfigDirs []string `json:"claude_config_dirs,omitempty"`

	// path is where this config was loaded from (or would be written to).
	path                  string `json:"-"`
	dialRetriesConfigured bool
	// serverSaved: someone named the server, ServerURL is not only the build's default filled in.
	serverSaved bool
	// fileBar is the file's status bar when it has a wrong value: Save writes it back unchanged.
	fileBar    *StatusBarConfig
	barProblem error
}

// StatusBarConfig controls the optional local status line. It has no effect on
// the remote terminal byte stream.
type StatusBarConfig struct {
	// Mode is auto or off. Auto enables only on compatible interactive terminals.
	Mode string `json:"mode,omitempty"`
	// Fullscreen controls whether the bar hides while a remote application owns
	// the terminal's alternate screen. Hide is the safe default.
	Fullscreen string `json:"fullscreen,omitempty"`
	// Theme is terminal, dark, or light. Terminal inherits the user's
	// configured terminal foreground and background colors.
	Theme string `json:"theme,omitempty"`
	// TerminalTitle publishes the computer and terminal names in the terminal title.
	TerminalTitle bool `json:"terminal_title,omitempty"`
	// Colors optionally override semantic colors supplied by the selected theme.
	Colors StatusBarColors `json:"colors,omitempty"`
	// NoticeSeconds controls how long non-error event notices remain visible.
	NoticeSeconds int `json:"notice_seconds,omitempty"`
	// Left, Center, and Right select ordered widgets for each status-bar region.
	// Supported widgets: computer, terminal, connection, and activity.
	// An explicit empty list hides that region.
	Left   []string `json:"left"`
	Center []string `json:"center"`
	Right  []string `json:"right"`
}

// StatusBarColors contains validated ANSI color names or #RRGGBB true-color values.
// Empty values inherit from the selected theme.
type StatusBarColors struct {
	Foreground string `json:"foreground,omitempty"`
	Background string `json:"background,omitempty"`
	Accent     string `json:"accent,omitempty"`
	Warning    string `json:"warning,omitempty"`
	Error      string `json:"error,omitempty"`
}

type DiagnosticsConfig struct {
	// EventLogPath overrides the default telemetry.jsonl next to config.json.
	EventLogPath string `json:"event_log_path,omitempty"`
	// DisableEventLog explicitly disables local metadata events.
	DisableEventLog bool `json:"disable_event_log,omitempty"`
	// MaxEventLogBytes bounds the local JSONL file before it is truncated.
	MaxEventLogBytes int64 `json:"max_event_log_bytes,omitempty"`
	// Telemetry is "on", "off" or empty (the build default). Off stops every automatic upload:
	// crash/error reports and the anonymous failure counters. Set with `pb config set telemetry`.
	Telemetry string `json:"telemetry,omitempty"`
}

// TelemetrySetting returns the stored telemetry choice ("on", "off" or "") from the config at
// path (DefaultPath when empty). Any read or parse failure returns "" so the caller uses its default.
func TelemetrySetting(path string) string {
	cfg, err := Load(path)
	if err != nil {
		return ""
	}
	switch cfg.Diagnostics.Telemetry {
	case "on", "off":
		return cfg.Diagnostics.Telemetry
	}
	return ""
}

// RouteSetting returns the persisted route of this machine's config file ("" when none or unreadable). pb and the
// host child register it with httptransport.SetRouteSource, so it is read per request: a change reaches a running
// daemon without a restart. Only the default config file counts, not --config.
func RouteSetting() string {
	path, err := DefaultPath()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var stored struct {
		Route string `json:"route"`
	}
	_ = json.Unmarshal(data, &stored) // only this key: another bad field must not drop the route
	return stored.Route
}

type AuthConfig struct {
	// AllowFileFallback records use of owner-only 0600 token files when the OS
	// credential service is unavailable, as is common on headless Linux.
	AllowFileFallback bool `json:"allow_file_fallback,omitempty"`
	// ProfileDir overrides the shared profile directory (primarily for managed/headless installs).
	ProfileDir string `json:"profile_dir,omitempty"`
}

// ConnectConfig tunes how the CLI waits for an idle machine and its helper route.
type ConnectConfig struct {
	// ReadyTimeoutSeconds caps how long to poll for the tunnel to become
	// connectable before giving up. Defaults to DefaultReadyTimeoutSeconds.
	ReadyTimeoutSeconds int `json:"ready_timeout_seconds,omitempty"`
	// PollIntervalSeconds is the gap between readiness polls. Defaults to
	// DefaultPollIntervalSeconds.
	PollIntervalSeconds int `json:"poll_interval_seconds,omitempty"`
	DialRetries         int `json:"dial_retries"`
	DialRetrySeconds    int `json:"dial_retry_seconds,omitempty"`
	// TerminalOutputQueueChunks bounds buffered remote output events: pb connect's queue between the link and the screen and the
	// daemon's queue before its local stream. What waits there is painted after a Ctrl-C however slow the screen is, so it
	// stays at a couple of chunks.
	TerminalOutputQueueChunks int `json:"terminal_output_queue_chunks,omitempty"`
	// TerminalOutputBatchMilliseconds coalesces animation bursts before local rendering.
	TerminalOutputBatchMilliseconds int `json:"terminal_output_batch_milliseconds,omitempty"`
	// TerminalOutputBufferBytes controls each local terminal output read.
	TerminalOutputBufferBytes int `json:"terminal_output_buffer_bytes,omitempty"`
	// InputPartialFlushMilliseconds bounds how long input bytes that could
	// begin a bracketed-paste start marker (e.g. a bare ESC keypress) are
	// withheld before being forwarded to the remote terminal. Negative
	// disables the flush.
	InputPartialFlushMilliseconds int `json:"input_partial_flush_milliseconds,omitempty"`
}

const (
	DefaultReadyTimeoutSeconds           = 180
	DefaultPollIntervalSeconds           = 3
	DefaultDialRetries                   = 6
	DefaultDialRetrySeconds              = 2
	DefaultTelemetryMaxBytes             = 5 * 1024 * 1024
	DefaultTerminalOutputQueueChunks     = 2
	DefaultTerminalOutputBufferBytes     = 128 * 1024
	DefaultInputPartialFlushMilliseconds = 1
	PeerConnectTimeoutMilliseconds       = 20000
	// PeerReachWindowMinutes is how long pb doctor accepts a peer's last successful connection as proof that peers are reachable.
	PeerReachWindowMinutes        = 10
	DefaultStatusBarMode          = "auto"
	DefaultStatusBarFullscreen    = "hide"
	DefaultStatusBarTheme         = "terminal"
	DefaultStatusBarNoticeSeconds = 5
)

var (
	DefaultStatusBarLeft   = []string{"computer", "terminal"}
	DefaultStatusBarCenter = []string{"activity"}
	DefaultStatusBarRight  = []string{"connection"}
)

// DefaultStatusBarConfig returns an independent copy of the product defaults.
func DefaultStatusBarConfig() StatusBarConfig {
	return StatusBarConfig{
		Mode:          DefaultStatusBarMode,
		Fullscreen:    DefaultStatusBarFullscreen,
		Theme:         DefaultStatusBarTheme,
		NoticeSeconds: DefaultStatusBarNoticeSeconds,
		Left:          append([]string(nil), DefaultStatusBarLeft...),
		Center:        append([]string(nil), DefaultStatusBarCenter...),
		Right:         append([]string(nil), DefaultStatusBarRight...),
	}
}

// TerminalEnv is the complete supported PTY capability environment.
var TerminalEnv = []string{
	"TERM",
	"COLORTERM",
	"TERM_PROGRAM",
	"TERM_PROGRAM_VERSION",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
}

// Warn tells the person about a config value pb did not take; warnedStatusBars says it once for each file.
var (
	Warn             = func(message string) { fmt.Fprintln(os.Stderr, message) }
	warnedStatusBars sync.Map
)

// StatusBarProblem is why the file's status bar is not in use, or nil.
func (c *Config) StatusBarProblem() error { return c.barProblem }

// SetStatusBar replaces the status bar, also one the file holds that pb did not take.
func (c *Config) SetStatusBar(bar StatusBarConfig) {
	c.StatusBar, c.fileBar, c.barProblem = bar, nil, nil
}

// Path returns the resolved config file location.
func (c *Config) Path() string { return c.path }

func (c *Config) TelemetryPath() string {
	if c.Diagnostics.DisableEventLog {
		return ""
	}
	if c.Diagnostics.EventLogPath != "" {
		if filepath.IsAbs(c.Diagnostics.EventLogPath) {
			return c.Diagnostics.EventLogPath
		}
		return filepath.Join(filepath.Dir(c.path), c.Diagnostics.EventLogPath)
	}
	return filepath.Join(filepath.Dir(c.path), "telemetry.jsonl")
}

// DefaultPath is the machine's config file, statedir.ConfigDir()/config.json. PAPERBOAT_CONFIG overrides it only
// for a process that is not root (statedir.UserOverride).
func DefaultPath() (string, error) {
	if p := statedir.UserOverride(EnvConfigPath); p != "" {
		return filepath.Abs(p)
	}
	return filepath.Join(statedir.ConfigDir(), "config.json"), nil
}

// Load reads the config at path (or DefaultPath when path is empty). A missing
// file is not an error; commands report any required missing policy fields.
func Load(path string) (*Config, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}

	cfg := &Config{path: path}
	data, err := os.ReadFile(path)
	switch {
	case credentialAbsenceOnly(err):
		// No file yet: fall through with defaults applied below.
	case err != nil:
		return nil, safeConfigCause("config file could not be read", err)
	default:
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, safeConfigCause("config file is invalid", err)
		}
		cfg.path = path
		var raw struct {
			Connect map[string]json.RawMessage `json:"connect"`
		}
		if json.Unmarshal(data, &raw) == nil {
			_, cfg.dialRetriesConfigured = raw.Connect["dial_retries"]
		}
	}

	cfg.serverSaved = strings.TrimSpace(cfg.ServerURL) != ""
	cfg.applyDefaults()
	// A wrong status bar value never stops pb: the default bar is used and the file keeps its own until reset.
	if problem := cfg.StatusBar.validate(); problem != nil {
		fileBar := cfg.StatusBar
		cfg.StatusBar = DefaultStatusBarConfig()
		cfg.fileBar, cfg.barProblem = &fileBar, fmt.Errorf("%s: %w; the default status bar is used. Run `pb config status-bar reset` to repair it.", path, problem)
		if _, warned := warnedStatusBars.LoadOrStore(path, true); !warned {
			Warn(cfg.barProblem.Error())
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ServerSaved is whether the file names the server, which a sign-in or pairing does.
func (c *Config) ServerSaved() bool { return c.serverSaved }

// SetServer names the server, also when it is the build's default: Save then writes it.
func (c *Config) SetServer(address string) { c.ServerURL, c.serverSaved = address, true }

func (c *Config) applyDefaults() {
	if strings.TrimSpace(c.ServerURL) == "" {
		c.ServerURL = strings.TrimSpace(buildinfo.DefaultServerURL)
	}
	if c.Diagnostics.MaxEventLogBytes == 0 {
		c.Diagnostics.MaxEventLogBytes = DefaultTelemetryMaxBytes
	}
	if c.FilePaste.MaxQueuedInputBytes == 0 {
		c.FilePaste.MaxQueuedInputBytes = DefaultMaxQueuedInputBytes
	}
	if c.Connect.ReadyTimeoutSeconds == 0 {
		c.Connect.ReadyTimeoutSeconds = DefaultReadyTimeoutSeconds
	}
	if c.Connect.PollIntervalSeconds == 0 {
		c.Connect.PollIntervalSeconds = DefaultPollIntervalSeconds
	}
	if c.Connect.DialRetries == 0 && !c.dialRetriesConfigured {
		c.Connect.DialRetries = DefaultDialRetries
	}
	if c.Connect.DialRetrySeconds == 0 {
		c.Connect.DialRetrySeconds = DefaultDialRetrySeconds
	}
	if c.Connect.TerminalOutputQueueChunks <= 0 {
		c.Connect.TerminalOutputQueueChunks = DefaultTerminalOutputQueueChunks
	}
	if c.Connect.TerminalOutputBufferBytes <= 0 {
		c.Connect.TerminalOutputBufferBytes = DefaultTerminalOutputBufferBytes
	}
	if c.Connect.InputPartialFlushMilliseconds == 0 {
		c.Connect.InputPartialFlushMilliseconds = DefaultInputPartialFlushMilliseconds
	}
	if c.StatusBar.Mode == "" {
		c.StatusBar.Mode = DefaultStatusBarMode
	}
	if c.StatusBar.Fullscreen == "" {
		c.StatusBar.Fullscreen = DefaultStatusBarFullscreen
	}
	if c.StatusBar.Theme == "" {
		c.StatusBar.Theme = DefaultStatusBarTheme
	}
	if c.StatusBar.NoticeSeconds == 0 {
		c.StatusBar.NoticeSeconds = DefaultStatusBarNoticeSeconds
	}
	if c.StatusBar.Left == nil {
		c.StatusBar.Left = append([]string(nil), DefaultStatusBarLeft...)
	}
	if c.StatusBar.Center == nil {
		c.StatusBar.Center = append([]string(nil), DefaultStatusBarCenter...)
	}
	if c.StatusBar.Right == nil {
		c.StatusBar.Right = append([]string(nil), DefaultStatusBarRight...)
	}
	c.StatusBar.Mode = strings.ToLower(strings.TrimSpace(c.StatusBar.Mode))
	c.StatusBar.Fullscreen = strings.ToLower(strings.TrimSpace(c.StatusBar.Fullscreen))
	c.StatusBar.Theme = strings.ToLower(strings.TrimSpace(c.StatusBar.Theme))
	c.StatusBar.Left = normalizeStatusWidgets(c.StatusBar.Left)
	c.StatusBar.Center = normalizeStatusWidgets(c.StatusBar.Center)
	c.StatusBar.Right = normalizeStatusWidgets(c.StatusBar.Right)
	c.StatusBar.Colors.Foreground = strings.ToLower(strings.TrimSpace(c.StatusBar.Colors.Foreground))
	c.StatusBar.Colors.Background = strings.ToLower(strings.TrimSpace(c.StatusBar.Colors.Background))
	c.StatusBar.Colors.Accent = strings.ToLower(strings.TrimSpace(c.StatusBar.Colors.Accent))
	c.StatusBar.Colors.Warning = strings.ToLower(strings.TrimSpace(c.StatusBar.Colors.Warning))
	c.StatusBar.Colors.Error = strings.ToLower(strings.TrimSpace(c.StatusBar.Colors.Error))
}

func normalizeStatusWidgets(values []string) []string {
	for index := range values {
		values[index] = strings.ToLower(strings.TrimSpace(values[index]))
	}
	return values
}

// Validate checks the complete effective configuration. Callers that mutate a
// loaded Config can use it before presenting success.
func (c *Config) Validate() error {
	if len(c.Favorites) > MaxFavorites {
		return fmt.Errorf("favorites cannot contain more than %d items", MaxFavorites)
	}
	seenFavorites := make(map[string]struct{}, len(c.Favorites))
	for _, favorite := range c.Favorites {
		if favorite.Kind != "machine" && favorite.Kind != "session" {
			return fmt.Errorf("favorites contains unsupported kind %q", favorite.Kind)
		}
		if strings.TrimSpace(favorite.ID) == "" {
			return fmt.Errorf("favorites contains an empty id")
		}
		key := favorite.Kind + ":" + favorite.ID
		if _, exists := seenFavorites[key]; exists {
			return fmt.Errorf("favorites contains duplicate %q", key)
		}
		seenFavorites[key] = struct{}{}
	}
	if c.Connect.TerminalOutputBatchMilliseconds < 0 {
		return fmt.Errorf("connect.terminal_output_batch_milliseconds cannot be negative")
	}
	if c.Connect.InputPartialFlushMilliseconds < 0 {
		return fmt.Errorf("connect.input_partial_flush_milliseconds cannot be negative")
	}
	return c.StatusBar.validate()
}

func (s StatusBarConfig) validate() error {
	switch strings.ToLower(strings.TrimSpace(s.Mode)) {
	case "auto", "off":
	default:
		return fmt.Errorf("status_bar.mode must be auto or off, not %q", s.Mode)
	}
	switch strings.ToLower(strings.TrimSpace(s.Fullscreen)) {
	case "hide", "show":
	default:
		return fmt.Errorf("status_bar.fullscreen must be hide or show")
	}
	switch strings.ToLower(strings.TrimSpace(s.Theme)) {
	case "terminal", "dark", "light":
	default:
		return fmt.Errorf("status_bar.theme must be terminal, dark, or light, not %q", s.Theme)
	}
	if s.NoticeSeconds < 1 || s.NoticeSeconds > 60 {
		return fmt.Errorf("status_bar.notice_seconds must be between 1 and 60")
	}
	for field, value := range map[string]string{
		"foreground": s.Colors.Foreground,
		"background": s.Colors.Background,
		"accent":     s.Colors.Accent,
		"warning":    s.Colors.Warning,
		"error":      s.Colors.Error,
	} {
		if !validStatusColor(value) {
			return fmt.Errorf("status_bar.colors.%s must be an ANSI color name or #RRGGBB", field)
		}
	}
	seen := make(map[string]string, len(s.Left)+len(s.Center)+len(s.Right))
	for region, widgets := range map[string][]string{"left": s.Left, "center": s.Center, "right": s.Right} {
		for _, widget := range widgets {
			widget = strings.ToLower(strings.TrimSpace(widget))
			switch widget {
			case "computer", "terminal", "connection", "activity":
			default:
				return fmt.Errorf("status_bar.%s has unsupported widget %q", region, widget)
			}
			if firstRegion, ok := seen[widget]; ok {
				return fmt.Errorf("status_bar.%s repeats widget %q already used in status_bar.%s", region, widget, firstRegion)
			}
			seen[widget] = region
		}
	}
	return nil
}

func (c *Config) IsFavorite(kind, id string) bool {
	for _, favorite := range c.Favorites {
		if favorite.Kind == kind && favorite.ID == id {
			return true
		}
	}
	return false
}

func (c *Config) SetFavorite(kind, id string, favorite bool) error {
	for index, item := range c.Favorites {
		if item.Kind != kind || item.ID != id {
			continue
		}
		if !favorite {
			c.Favorites = append(c.Favorites[:index], c.Favorites[index+1:]...)
		}
		return nil
	}
	if !favorite {
		return nil
	}
	if len(c.Favorites) >= MaxFavorites {
		return ErrFavoriteLimit
	}
	c.Favorites = append(c.Favorites, Favorite{Kind: kind, ID: id})
	return nil
}

func validStatusColor(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "default" {
		return true
	}
	if len(value) == 7 && value[0] == '#' {
		for _, r := range value[1:] {
			if !strings.ContainsRune("0123456789abcdef", r) {
				return false
			}
		}
		return true
	}
	_, ok := map[string]struct{}{
		"black": {}, "red": {}, "green": {}, "yellow": {}, "blue": {}, "magenta": {}, "cyan": {}, "white": {},
		"bright_black": {}, "bright_red": {}, "bright_green": {}, "bright_yellow": {}, "bright_blue": {},
		"bright_magenta": {}, "bright_cyan": {}, "bright_white": {},
	}[value]
	return ok
}

// Save writes the config to its path, creating parent dirs as needed.
func (c *Config) Save() error {
	c.serverSaved = strings.TrimSpace(c.ServerURL) != "" && (c.serverSaved || c.ServerURL != strings.TrimSpace(buildinfo.DefaultServerURL))
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return err
	}
	if c.path == "" {
		p, err := DefaultPath()
		if err != nil {
			return err
		}
		c.path = p
	}
	// Created like a shared-lock parent: from an elevated token a plain MkdirAll leaves Administrators as the
	// owner, which the locks taken beside the config refuse.
	if _, err := os.Lstat(filepath.Dir(c.path)); errors.Is(err, os.ErrNotExist) {
		err = prepareSharedLockParent(filepath.Dir(c.path))
		if err != nil {
			return safeConfigCause("config directory could not be created", err)
		}
	} else if err != nil {
		return safeConfigCause("config directory could not be read", err)
	}
	file := *c
	if !c.serverSaved { // a setting changed before any sign-in: the default filled in is nobody's choice of a server
		file.ServerURL = ""
	}
	if c.fileBar != nil {
		file.StatusBar = *c.fileBar
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return safeConfigCause("config file could not be encoded", err)
	}
	data = append(data, '\n')
	if err := atomicfile.Write(c.path, data, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return safeConfigCause("config file could not be stored", err)
	}
	return nil
}

// NormalizeServerURL accepts the public Paperboat API URL. HTTP is restricted
// to loopback for local development; other targets must use HTTPS.
func NormalizeServerURL(value string) (string, error) {
	raw := strings.TrimSpace(value)
	u, err := url.Parse(raw)
	if err != nil {
		return "", safeConfigCause("invalid Paperboat server URL", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errorsNewServerURL()
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return "", errorsNewServerURL()
	}
	host := u.Hostname()
	if host == "" {
		return "", errorsNewServerURL()
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(host)
		if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("Paperboat server URL must use HTTPS unless the host is loopback")
		}
	} else if u.Scheme != "https" {
		return "", fmt.Errorf("Paperboat server URL must use HTTPS")
	}
	u.Path = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func errorsNewServerURL() error { return fmt.Errorf("invalid Paperboat server URL") }
