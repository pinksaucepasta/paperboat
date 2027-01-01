package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

const gsettings = "/usr/bin/gsettings"
const envCommand = "/usr/bin/env"
const systemctl = "/usr/bin/systemctl"
const gnomeProxySchema = "org.gnome.system.proxy"

// LinuxAdapter sets the GNOME proxy setting (org.gnome.system.proxy) of the login user's desktop session, which
// Firefox reads on every desktop and Chrome on most. In a KDE session it also sets KDE's (kioslaverc), which Chrome reads
// there. On every other desktop (Xfce, LXQt, a window manager) Chrome reads no setting, and NeedsPolicy says so. The worker runs with a fresh environment, so the session bus is found where systemd places it, and the
// session from the user manager's environment. No bus or session means there is no desktop to configure yet.
type LinuxAdapter struct {
	runner CommandRunner
	getenv func(string) string
	isBus  func(string) bool
}

func NewLinuxAdapter(runner CommandRunner, getenv func(string) string) *LinuxAdapter {
	return &LinuxAdapter{runner: runner, getenv: getenv, isBus: isSocket}
}
func (a *LinuxAdapter) Name() string { return "linux-desktop" }

// linuxState is the GNOME setting (Mode is "" where the system has none) and, in a KDE session, KDE's.
type linuxState struct {
	Mode, URL string
	KDE       *kdeState `json:",omitempty"`
	// Policy: Chrome reads neither. EnvProxy: it reads a proxy the session names in its environment instead.
	Policy, EnvProxy bool `json:",omitempty"`
}

func isSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// sessionBus is the login session's D-Bus address and runtime directory; the address is "" when there is no bus.
func (a *LinuxAdapter) sessionBus() (string, string) {
	if a.getenv == nil {
		return "", ""
	}
	dir := a.getenv("XDG_RUNTIME_DIR")
	if !path.IsAbs(dir) {
		dir = path.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	if address := a.getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" {
		return address, dir
	}
	if socket := path.Join(dir, "bus"); a.isBus(socket) {
		return "unix:path=" + socket, dir
	}
	return "", dir
}

// session is the environment of the user's graphical session: this process's own, else the user's systemd manager's. It is
// nil for a user without one (a lingering user has a bus but no desktop there).
func (a *LinuxAdapter) session(ctx context.Context, bus, dir string) (map[string]string, error) {
	env := map[string]string{}
	if a.getenv("XDG_CURRENT_DESKTOP") != "" {
		for _, key := range append([]string{"XDG_CURRENT_DESKTOP", "KDE_SESSION_VERSION"}, proxyVariables...) {
			env[key] = a.getenv(key)
		}
		return env, nil
	}
	out, err := a.runner.Run(ctx, envCommand, "DBUS_SESSION_BUS_ADDRESS="+bus, "XDG_RUNTIME_DIR="+dir, systemctl, "--user", "show-environment")
	if ctxErr := proxyContextError(ctx); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			env[key] = strings.TrimSpace(value)
		}
	}
	if env["XDG_CURRENT_DESKTOP"] == "" && env["DISPLAY"] == "" && env["WAYLAND_DISPLAY"] == "" {
		return nil, nil
	}
	return env, nil
}

// proxyVariables are what Chrome reads where there is no desktop setting.
var proxyVariables = []string{"auto_proxy", "all_proxy", "http_proxy", "https_proxy", "AUTO_PROXY", "ALL_PROXY", "HTTP_PROXY", "HTTPS_PROXY"}

// gnomeDesktops are those where Chrome reads the GNOME setting.
var gnomeDesktops = []string{"GNOME", "Unity", "X-Cinnamon", "Deepin", "Pantheon", "UKUI", "MATE"}

// gsettings runs gsettings on the session bus.
func (a *LinuxAdapter) gsettings(ctx context.Context, bus string, args ...string) ([]byte, error) {
	return a.runner.Run(ctx, envCommand, append([]string{"DBUS_SESSION_BUS_ADDRESS=" + bus, gsettings}, args...)...)
}

// bus is the session bus every call runs on.
func (a *LinuxAdapter) bus() (bus, dir string, err error) {
	bus, dir = a.sessionBus()
	if bus == "" || strings.ContainsAny(bus+dir, "\x00\n") {
		return "", "", fmt.Errorf("%w: no desktop session bus for this user", ErrUnsupported)
	}
	return bus, dir, nil
}

// NeedsPolicy reports whether only a browser policy gives this user's Chrome the PAC, now that the settings are made. known is
// false without a graphical session.
func (a *LinuxAdapter) NeedsPolicy(ctx context.Context) (needed, known bool, err error) {
	raw, err := a.Snapshot(ctx)
	if UnsupportedOnly(err) {
		return false, false, nil
	}
	var s linuxState
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		return false, false, err
	}
	other, err := a.Other(raw)
	// KDE unset: the user logged in to KDE after the settings were made elsewhere.
	return !other && (s.Policy || s.KDE != nil && s.KDE.Type == kdeNone), true, err
}

// Snapshot needs a graphical session.
func (a *LinuxAdapter) Snapshot(ctx context.Context) (resultValue json.RawMessage, resultErr error) {
	defer protectProxyResult(&resultErr)
	bus, dir, err := a.bus()
	if err != nil {
		return nil, err
	}
	session, err := a.session(ctx, bus, dir)
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("%w: this user has no desktop session", ErrUnsupported)
	}
	var has linuxState
	writable, err := a.gsettings(ctx, bus, "writable", gnomeProxySchema, "mode")
	if ctxErr := proxyContextError(ctx); ctxErr != nil {
		return nil, ctxErr // a timeout or stop is not "no desktop"
	}
	if err == nil && strings.TrimSpace(string(writable)) == "true" {
		has.Mode = "'none'"
	}
	desktop := strings.Split(session["XDG_CURRENT_DESKTOP"], ":")
	if slices.Contains(desktop, "KDE") {
		if has.KDE, err = a.findKDE(ctx, bus, session["KDE_SESSION_VERSION"]); err != nil {
			return nil, err
		}
	}
	gnome := has.Mode != "" && slices.ContainsFunc(gnomeDesktops, func(name string) bool { return slices.Contains(desktop, name) })
	has.Policy = has.KDE == nil && !gnome
	has.EnvProxy = has.Policy && slices.ContainsFunc(proxyVariables, func(key string) bool { return session[key] != "" })
	state, err := a.read(ctx, has)
	if err != nil {
		return nil, err
	}
	return json.Marshal(state)
}

// read reads the settings that has names. Undoing needs no desktop session, only the bus (uninstall over ssh after the
// user logged out of the desktop).
func (a *LinuxAdapter) read(ctx context.Context, has linuxState) (linuxState, error) {
	bus, _, err := a.bus()
	if err != nil {
		return linuxState{}, err
	}
	s := linuxState{Policy: has.Policy, EnvProxy: has.EnvProxy}
	if has.Mode != "" {
		mode, err := a.gsettings(ctx, bus, "get", gnomeProxySchema, "mode")
		if err != nil {
			return linuxState{}, err
		}
		url, err := a.gsettings(ctx, bus, "get", gnomeProxySchema, "autoconfig-url")
		if err != nil {
			return linuxState{}, err
		}
		s.Mode, s.URL = strings.TrimSpace(string(mode)), strings.TrimSpace(string(url))
	}
	if has.KDE != nil {
		if s.KDE, err = a.readKDE(ctx, bus, has.KDE.Version); err != nil {
			return linuxState{}, err
		}
	}
	return s, nil
}

// current is the prior snapshot and what its settings are now.
func (a *LinuxAdapter) current(ctx context.Context, raw json.RawMessage) (now, prior linuxState, err error) {
	if err := json.Unmarshal(raw, &prior); err != nil {
		return now, prior, err
	}
	if prior.Mode == "" && prior.KDE == nil && !prior.Policy || (prior.Mode == "") != (prior.URL == "") {
		return now, prior, errors.New("invalid desktop proxy snapshot")
	}
	now, err = a.read(ctx, prior)
	return now, prior, err
}

// Other reports a manual proxy, or an automatic one that is not Paperboat's (with no URL it is WPAD).
func (a *LinuxAdapter) Other(raw json.RawMessage) (bool, error) {
	var s linuxState
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s.Mode == "'manual'" || s.Mode == "'auto'" && !httptransport.IsOwnPAC(strings.Trim(s.URL, `'"`)) ||
		s.KDE != nil && s.KDE.other() || s.EnvProxy, nil
}

// UsesOwnPAC reports that a browser of this user is pointed at Paperboat by a desktop setting.
func (a *LinuxAdapter) UsesOwnPAC(raw json.RawMessage) (bool, error) {
	var s linuxState
	err := json.Unmarshal(raw, &s)
	return s.Mode == "'auto'" && httptransport.IsOwnPAC(strings.Trim(s.URL, `'"`)) || s.KDE != nil && s.KDE.Type == kdePAC && httptransport.IsOwnPAC(s.KDE.Script), err
}

func (a *LinuxAdapter) Install(ctx context.Context, raw json.RawMessage, pac string) (resultErr error) {
	defer protectProxyResult(&resultErr)
	var prior linuxState
	if err := json.Unmarshal(raw, &prior); err != nil {
		return err
	}
	want := linuxState{}
	if prior.Mode != "" {
		want.Mode, want.URL = "'auto'", strconv.Quote(pac)
	}
	if prior.KDE != nil {
		want.KDE = &kdeState{Version: prior.KDE.Version, Type: kdePAC, Script: pac}
	}
	return a.write(ctx, want)
}

// write sets the address before the mode, so no browser meets the mode with an old address.
func (a *LinuxAdapter) write(ctx context.Context, s linuxState) error {
	bus, _, err := a.bus()
	if err != nil {
		return err
	}
	if s.Mode != "" {
		if _, err := a.gsettings(ctx, bus, "set", gnomeProxySchema, "autoconfig-url", s.URL); err != nil {
			return err
		}
		if _, err := a.gsettings(ctx, bus, "set", gnomeProxySchema, "mode", s.Mode); err != nil {
			return err
		}
	}
	if s.KDE != nil {
		return a.writeKDE(ctx, bus, *s.KDE)
	}
	return nil
}

func gnomeURLIs(value, pac string) bool {
	return pac != "" && (value == strconv.Quote(pac) || value == "'"+pac+"'")
}

func (a *LinuxAdapter) Owns(ctx context.Context, prior json.RawMessage, pac string) (bool, error) {
	return a.OwnsTransition(ctx, prior, pac, pac)
}

func (a *LinuxAdapter) OwnsTransition(ctx context.Context, prior json.RawMessage, oldURL, newURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	now, _, err := a.current(ctx, prior)
	if err != nil {
		return false, err
	}
	gnome := now.Mode == "" || now.Mode == "'auto'" && (gnomeURLIs(now.URL, oldURL) || gnomeURLIs(now.URL, newURL))
	kde := now.KDE == nil || now.KDE.Type == kdePAC && (now.KDE.Script == oldURL || now.KDE.Script == newURL)
	return gnome && kde, nil
}

func (a *LinuxAdapter) OwnsRestoration(ctx context.Context, raw json.RawMessage, pacURL, previousPACURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	now, prior, err := a.current(ctx, raw)
	if err != nil {
		return false, err
	}
	gnome := (now.Mode == prior.Mode || now.Mode == "'auto'") &&
		(now.URL == prior.URL || gnomeURLIs(now.URL, pacURL) || gnomeURLIs(now.URL, previousPACURL))
	kde := now.KDE == nil || (now.KDE.Type == prior.KDE.Type || now.KDE.Type == kdePAC) &&
		(now.KDE.Script == prior.KDE.Script || now.KDE.Script == pacURL || now.KDE.Script == previousPACURL)
	return gnome && kde, nil
}

func (a *LinuxAdapter) Matches(ctx context.Context, raw json.RawMessage) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	now, prior, err := a.current(ctx, raw)
	return err == nil && reflect.DeepEqual(now, prior), err
}

func (a *LinuxAdapter) Restore(ctx context.Context, raw json.RawMessage) (resultErr error) {
	defer protectProxyResult(&resultErr)
	_, prior, err := a.current(ctx, raw)
	if err != nil {
		return err
	}
	return a.write(ctx, prior)
}
