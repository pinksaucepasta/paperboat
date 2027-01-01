package privateproxyconfig

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeDesktop is a user's session: the environment of their systemd manager, the GNOME setting, KDE's file and the guard.
type fakeDesktop struct {
	session   string // what systemctl --user show-environment prints
	gsettings bool
	mode, url string
	kdeTools  string // the Plasma version whose tools are installed
	kdeType   string
	kdeScript string
	given     string // the PAC the guard serves this user's browsers
	writes    int
	buses     []string
	fail      string // a command that fails
}

func (d *fakeDesktop) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	line := strings.Join(args, " ")
	value := args[len(args)-1]
	d.buses = append(d.buses, args[0])
	tool := func(name string) bool {
		return strings.Contains(line, "/usr/bin/"+name+d.kdeTools+" ") && d.kdeTools != ""
	}
	switch {
	case d.fail != "" && strings.Contains(line, d.fail):
		return nil, errors.New("failed")
	case strings.Contains(line, "show-environment"):
		return []byte(d.session), nil
	case strings.Contains(line, "/usr/bin/gsettings") && !d.gsettings:
		return nil, errors.New("no such schema")
	case strings.Contains(line, " writable "):
		return []byte("true\n"), nil
	case strings.Contains(line, " get ") && value == "mode":
		return []byte(d.mode + "\n"), nil
	case strings.Contains(line, " get "):
		return []byte(d.url + "\n"), nil
	case strings.Contains(line, " set ") && args[len(args)-2] == "mode":
		d.mode, d.writes = value, d.writes+1
	case strings.Contains(line, " set "):
		d.url, d.writes = value, d.writes+1
	case tool("kreadconfig") && strings.Contains(line, "ProxyType"):
		if d.kdeType == "" {
			return []byte(value + "\n"), nil
		}
		return []byte(d.kdeType + "\n"), nil
	case tool("kreadconfig"):
		return []byte(d.kdeScript + "\n"), nil
	case tool("kwriteconfig") && strings.Contains(line, "ProxyType"):
		d.kdeType, d.writes = value, d.writes+1
	case tool("kwriteconfig"):
		d.kdeScript, d.writes = value, d.writes+1
	case strings.Contains(line, "config"):
		return nil, errors.New("no such tool")
	}
	return nil, nil
}

func (d *fakeDesktop) Install(_ context.Context, pac string) error { d.given = pac; return nil }
func (d *fakeDesktop) Remove(context.Context) error                { d.given = ""; return nil }

func (d *fakeDesktop) manager(t *testing.T, journal string) *Manager {
	t.Helper()
	a := NewLinuxAdapter(d, func(key string) string { return map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"}[key] }, d)
	a.isBus = func(path string) bool { return path == "/run/user/1000/bus" }
	manager, err := New(journal, a)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

// Every kind of desktop is set the way its browsers read it, follows a new address, and is put back, also by another
// process after the user logged out.
func TestLinuxSetsWhatTheBrowsersOfEachDesktopRead(t *testing.T) {
	const next = "http://127.0.0.1:17392/proxy-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.pac"
	first := strings.Replace(next, "b.pac", "a.pac", 1)
	for name, c := range map[string]struct {
		desktop            fakeDesktop
		gnome, kde, policy bool
	}{
		"GNOME":                 {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=ubuntu:GNOME", gsettings: true}, gnome: true},
		"Cinnamon":              {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=X-Cinnamon", gsettings: true}, gnome: true},
		"KDE 6":                 {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=KDE\nKDE_SESSION_VERSION=6", gsettings: true, kdeTools: "6"}, gnome: true, kde: true},
		"KDE 5, no GNOME":       {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=KDE\nKDE_SESSION_VERSION=5", kdeTools: "5"}, kde: true},
		"KDE without its tools": {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=KDE", gsettings: true}, gnome: true, policy: true},
		"Xfce":                  {desktop: fakeDesktop{session: "XDG_CURRENT_DESKTOP=XFCE", gsettings: true}, gnome: true, policy: true},
		"window manager":        {desktop: fakeDesktop{session: "WAYLAND_DISPLAY=wayland-1"}, policy: true},
	} {
		t.Run(name, func(t *testing.T) {
			d := c.desktop
			d.mode, d.url = "'none'", "'http://old.example.test/p.pac'"
			journal := filepath.Join(t.TempDir(), "j")
			manager := d.manager(t, journal)
			check := func(pac string) {
				t.Helper()
				want := fakeDesktop{mode: "'none'", url: "'http://old.example.test/p.pac'"}
				if c.gnome {
					want.mode, want.url = "'auto'", `"`+pac+`"`
				}
				if c.kde {
					want.kdeType, want.kdeScript = "2", pac
				}
				if c.policy {
					want.given = pac
				}
				if d.mode != want.mode || d.url != want.url || d.kdeType != want.kdeType || d.kdeScript != want.kdeScript || d.given != want.given {
					t.Fatalf("got %+v\nwant %+v", d, want)
				}
			}
			if err := manager.Install(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			check(first)
			if err := manager.Refresh(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			check(next)
			if slices.ContainsFunc(d.buses, func(bus string) bool { return bus != "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus" }) {
				t.Fatalf("a command ran without the session bus: %v", d.buses)
			}
			d.session = "HOME=/home/u" // logged out of the desktop
			if err := d.manager(t, journal).Remove(t.Context()); err != nil {
				t.Fatal(err)
			}
			if d.mode != "'none'" || d.url != "'http://old.example.test/p.pac'" || d.kdeType != "" && d.kdeType != "0" || d.kdeScript != "" || d.given != "" {
				t.Fatalf("not put back: %+v", d)
			}
		})
	}
}

func TestLinuxLeavesAnotherProxyInPlace(t *testing.T) {
	for name, d := range map[string]*fakeDesktop{
		"manual":              {session: "XDG_CURRENT_DESKTOP=GNOME", mode: "'manual'", url: "''"},
		"company PAC":         {session: "XDG_CURRENT_DESKTOP=GNOME", mode: "'auto'", url: "'http://wpad.example.test/proxy.pac'"},
		"WPAD":                {session: "XDG_CURRENT_DESKTOP=GNOME", mode: "'auto'", url: "''"},
		"KDE manual":          {session: "XDG_CURRENT_DESKTOP=KDE", mode: "'none'", url: "''", kdeTools: "6", kdeType: "1"},
		"KDE company PAC":     {session: "XDG_CURRENT_DESKTOP=KDE", mode: "'none'", url: "''", kdeTools: "6", kdeType: "2", kdeScript: "http://wpad.example.test/p.pac"},
		"environment's, Xfce": {session: "XDG_CURRENT_DESKTOP=XFCE\nhttps_proxy=http://proxy.example.test", mode: "'none'", url: "''"},
	} {
		d.gsettings = true
		if err := d.manager(t, filepath.Join(t.TempDir(), "j")).Install(t.Context(), ownPAC); !errors.Is(err, ErrOtherProxy) || d.writes != 0 || d.given != "" {
			t.Errorf("%s: err=%v %+v", name, err, d)
		}
	}
}

// A lingering user has a bus but no session: nothing is written until they log in.
func TestLinuxWithoutASessionWritesNothing(t *testing.T) {
	d := &fakeDesktop{session: "HOME=/home/u", gsettings: true}
	if err := d.manager(t, filepath.Join(t.TempDir(), "j")).Install(t.Context(), ownPAC); !UnsupportedOnly(err) || d.writes != 0 || d.given != "" {
		t.Fatalf("err=%v %+v", err, d)
	}
}

// A new address that could not be set everywhere leaves the browsers on the address before, never without one.
func TestLinuxFailedRefreshKeepsTheAddressBefore(t *testing.T) {
	d := &fakeDesktop{session: "XDG_CURRENT_DESKTOP=XFCE", gsettings: true, mode: "'none'", url: "''"}
	manager := d.manager(t, filepath.Join(t.TempDir(), "j"))
	if err := manager.Install(t.Context(), ownPAC); err != nil {
		t.Fatal(err)
	}
	d.fail = " set org.gnome.system.proxy mode"
	if err := manager.Refresh(t.Context(), strings.Replace(ownPAC, "f.pac", "e.pac", 1)); err == nil {
		t.Fatal("the failure is not reported")
	}
	if d.given != ownPAC || d.mode != "'auto'" {
		t.Fatalf("%+v", d)
	}
}
