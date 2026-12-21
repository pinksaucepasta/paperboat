package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

const gsettings = "/usr/bin/gsettings"
const envCommand = "/usr/bin/env"
const systemctl = "/usr/bin/systemctl"
const gnomeProxySchema = "org.gnome.system.proxy"

// LinuxAdapter sets the GNOME proxy setting (org.gnome.system.proxy, which GNOME-family desktops, Chrome and
// Firefox read) of the login user's desktop session. hostd's worker runs with a fresh environment, so the
// session bus is found the way systemd places it ($XDG_RUNTIME_DIR/bus, else /run/user/<uid>/bus) when the
// environment does not name it, and the desktop is the one the user's systemd manager was told about at login
// (XDG_CURRENT_DESKTOP, which desktop sessions export to it). No bus, no desktop or no writable GNOME proxy
// setting means no desktop to configure yet.
type LinuxAdapter struct {
	runner CommandRunner
	getenv func(string) string
	isBus  func(string) bool
}

func NewLinuxAdapter(runner CommandRunner, getenv func(string) string) *LinuxAdapter {
	return &LinuxAdapter{runner: runner, getenv: getenv, isBus: isSocket}
}
func (a *LinuxAdapter) Name() string { return "linux-gnome-gsettings" }

type linuxState struct{ Mode, URL string }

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
	if !filepath.IsAbs(dir) {
		dir = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	if address := a.getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" {
		return address, dir
	}
	if path := filepath.Join(dir, "bus"); a.isBus(path) {
		return "unix:path=" + path, dir
	}
	return "", dir
}

// desktop is the user's desktop session: XDG_CURRENT_DESKTOP from the environment, else from the user's systemd
// manager. A lingering user without a desktop has a bus but no desktop there.
func (a *LinuxAdapter) desktop(ctx context.Context, bus, dir string) (string, error) {
	if desktop := a.getenv("XDG_CURRENT_DESKTOP"); desktop != "" {
		return desktop, nil
	}
	out, err := a.runner.Run(ctx, envCommand, "DBUS_SESSION_BUS_ADDRESS="+bus, "XDG_RUNTIME_DIR="+dir, systemctl, "--user", "show-environment")
	if ctxErr := proxyContextError(ctx); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(line, "XDG_CURRENT_DESKTOP="); ok {
			return strings.TrimSpace(value), nil
		}
	}
	return "", nil
}

// gsettings runs gsettings on the session bus.
func (a *LinuxAdapter) gsettings(ctx context.Context, bus string, args ...string) ([]byte, error) {
	return a.runner.Run(ctx, envCommand, append([]string{"DBUS_SESSION_BUS_ADDRESS=" + bus, gsettings}, args...)...)
}

// supported finds the session bus and checks the GNOME proxy setting is there and writable on it. A new setting also
// needs a desktop session; undoing one does not (uninstall over ssh after the user logged out of the desktop).
func (a *LinuxAdapter) supported(ctx context.Context, needDesktop bool) (string, error) {
	bus, dir := a.sessionBus()
	if bus == "" || strings.ContainsAny(bus+dir, "\x00\n") {
		return "", fmt.Errorf("%w: no desktop session bus for this user", ErrUnsupported)
	}
	if needDesktop {
		desktop, err := a.desktop(ctx, bus, dir)
		if err != nil {
			return "", err
		}
		if desktop == "" {
			return "", fmt.Errorf("%w: this user has no desktop session", ErrUnsupported)
		}
	}
	writable, err := a.gsettings(ctx, bus, "writable", gnomeProxySchema, "mode")
	if ctxErr := proxyContextError(ctx); ctxErr != nil {
		return "", ctxErr // a timeout or stop is not "no desktop"
	}
	if err != nil || strings.TrimSpace(string(writable)) != "true" {
		return "", fmt.Errorf("%w: the desktop session has no writable GNOME proxy setting", ErrUnsupported)
	}
	return bus, nil
}
func (a *LinuxAdapter) Snapshot(ctx context.Context) (resultValue json.RawMessage, resultErr error) {
	defer protectProxyResult(&resultErr)
	return a.read(ctx, true)
}

func (a *LinuxAdapter) read(ctx context.Context, needDesktop bool) (json.RawMessage, error) {
	bus, err := a.supported(ctx, needDesktop)
	if err != nil {
		return nil, err
	}
	mode, err := a.gsettings(ctx, bus, "get", gnomeProxySchema, "mode")
	if err != nil {
		return nil, err
	}
	url, err := a.gsettings(ctx, bus, "get", gnomeProxySchema, "autoconfig-url")
	if err != nil {
		return nil, err
	}
	return json.Marshal(linuxState{Mode: strings.TrimSpace(string(mode)), URL: strings.TrimSpace(string(url))})
}

// Other: a manual proxy, or an automatic one that is not Paperboat's (with no URL it is WPAD).
func (a *LinuxAdapter) Other(raw json.RawMessage) (bool, error) {
	var s linuxState
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s.Mode == "'manual'" || s.Mode == "'auto'" && !httptransport.IsOwnPAC(strings.Trim(s.URL, `'"`)), nil
}

func (a *LinuxAdapter) Install(ctx context.Context, _ json.RawMessage, pac string) (resultErr error) {
	defer protectProxyResult(&resultErr)
	bus, err := a.supported(ctx, true)
	if err != nil {
		return err
	}
	if _, err := a.gsettings(ctx, bus, "set", gnomeProxySchema, "autoconfig-url", strconv.Quote(pac)); err != nil {
		return err
	}
	_, err = a.gsettings(ctx, bus, "set", gnomeProxySchema, "mode", "'auto'")
	return err
}
func (a *LinuxAdapter) Owns(ctx context.Context, _ json.RawMessage, pac string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	raw, err := a.read(ctx, false)
	if err != nil {
		return false, err
	}
	var s linuxState
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s.Mode == "'auto'" && (s.URL == strconv.Quote(pac) || s.URL == "'"+pac+"'"), nil
}

func (a *LinuxAdapter) Matches(ctx context.Context, want json.RawMessage) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	got, err := a.read(ctx, false)
	if err != nil {
		return false, err
	}
	return string(got) == string(want), nil
}
func (a *LinuxAdapter) Restore(ctx context.Context, raw json.RawMessage) (resultErr error) {
	defer protectProxyResult(&resultErr)
	var s linuxState
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s.Mode == "" || s.URL == "" {
		return fmt.Errorf("invalid GNOME proxy snapshot")
	}
	bus, err := a.supported(ctx, false)
	if err != nil {
		return err
	}
	if _, err := a.gsettings(ctx, bus, "set", gnomeProxySchema, "autoconfig-url", s.URL); err != nil {
		return err
	}
	_, err = a.gsettings(ctx, bus, "set", gnomeProxySchema, "mode", s.Mode)
	return err
}

func (a *LinuxAdapter) OwnsTransition(ctx context.Context, _ json.RawMessage, oldURL, newURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	owned, err := a.Owns(ctx, nil, oldURL)
	if err != nil || owned {
		return owned, err
	}
	return a.Owns(ctx, nil, newURL)
}

func (a *LinuxAdapter) OwnsRestoration(ctx context.Context, prior json.RawMessage, pacURL, previousPACURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	raw, err := a.read(ctx, false)
	if err != nil {
		return false, err
	}
	var current, want linuxState
	if err := errors.Join(json.Unmarshal(raw, &current), json.Unmarshal(prior, &want)); err != nil {
		return false, err
	}
	ownedURL := func(pac string) bool {
		return pac != "" && (current.URL == strconv.Quote(pac) || current.URL == "'"+pac+"'")
	}
	return (current.Mode == want.Mode || current.Mode == "'auto'") && (current.URL == want.URL || ownedURL(pacURL) || ownedURL(previousPACURL)), nil
}
