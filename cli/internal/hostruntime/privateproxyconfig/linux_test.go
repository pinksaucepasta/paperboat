package privateproxyconfig

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDesktop is a user's session: the environment of their systemd manager, the GNOME setting and KDE's file.
type fakeDesktop struct {
	session   string // what systemctl --user show-environment prints
	gsettings bool
	mode, url string
	kdeTools  string // the Plasma version whose tools are installed
	kdeType   string
	kdeScript string
	writes    int
}

func (d *fakeDesktop) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != envCommand {
		return nil, errors.New("run without env")
	}
	// env takes its options before the first assignment, and then a command.
	for len(args) > 1 && args[0] == "-u" {
		args = args[2:]
	}
	if args[0] != "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus" {
		return nil, errors.New("run without the session bus")
	}
	for strings.Contains(args[0], "=") {
		args = args[1:]
	}
	if !strings.HasPrefix(args[0], "/usr/bin/") {
		return nil, errors.New("env: " + args[0] + ": no such file")
	}
	line := strings.Join(args, " ")
	value := args[len(args)-1]
	tool := func(name string) bool {
		return strings.Contains(line, "/usr/bin/"+name+d.kdeTools+" ") && d.kdeTools != ""
	}
	switch {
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

func (d *fakeDesktop) adapter() *LinuxAdapter {
	a := NewLinuxAdapter(d, func(key string) string { return map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"}[key] })
	a.isBus = func(path string) bool { return path == "/run/user/1000/bus" }
	return a
}

func (d *fakeDesktop) manager(t *testing.T, journal string) *Manager {
	t.Helper()
	manager, err := New(journal, d.adapter())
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
				if needed, known, err := d.adapter().NeedsPolicy(t.Context()); needed != c.policy || !known || err != nil {
					t.Fatalf("needs the policy: %v known: %v %v", needed, known, err)
				}
				if d.mode != want.mode || d.url != want.url || d.kdeType != want.kdeType || d.kdeScript != want.kdeScript {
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
			d.session = "HOME=/home/u" // logged out of the desktop
			if err := d.manager(t, journal).Remove(t.Context()); err != nil {
				t.Fatal(err)
			}
			if d.mode != "'none'" || d.url != "'http://old.example.test/p.pac'" || d.kdeType != "" && d.kdeType != "0" || d.kdeScript != "" {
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
		if err := d.manager(t, filepath.Join(t.TempDir(), "j")).Install(t.Context(), ownPAC); !errors.Is(err, ErrOtherProxy) || d.writes != 0 {
			t.Errorf("%s: err=%v %+v", name, err, d)
		}
	}
}

// A lingering user has a bus but no session: nothing is written until they log in.
func TestLinuxWithoutASessionWritesNothing(t *testing.T) {
	d := &fakeDesktop{session: "HOME=/home/u", gsettings: true}
	if err := d.manager(t, filepath.Join(t.TempDir(), "j")).Install(t.Context(), ownPAC); !UnsupportedOnly(err) || d.writes != 0 {
		t.Fatalf("err=%v %+v", err, d)
	}
}

// The settings were made on another desktop: the browsers of the one the user is logged in to now still get the PAC, unless it
// has a proxy of its own.
func TestLinuxNeedsPolicyFollowsTheDesktop(t *testing.T) {
	for _, c := range []struct {
		desktop       fakeDesktop
		needed, known bool
	}{
		{fakeDesktop{session: "XDG_CURRENT_DESKTOP=KDE", kdeTools: "6"}, true, true},
		{fakeDesktop{session: "XDG_CURRENT_DESKTOP=KDE", kdeTools: "6", kdeType: "1"}, false, true},
		{fakeDesktop{session: "XDG_CURRENT_DESKTOP=GNOME"}, false, true},
		{fakeDesktop{session: "XDG_CURRENT_DESKTOP=XFCE"}, true, true},
		{fakeDesktop{session: "XDG_CURRENT_DESKTOP=XFCE\nHTTPS_PROXY=http://proxy.example.test"}, false, true},
		{fakeDesktop{session: "HOME=/home/u"}, false, false},
	} {
		c.desktop.gsettings, c.desktop.mode, c.desktop.url = true, "'auto'", "'"+ownPAC+"'"
		if needed, known, err := c.desktop.adapter().NeedsPolicy(t.Context()); needed != c.needed || known != c.known || err != nil {
			t.Errorf("%q: needed=%v known=%v %v", c.desktop.session, needed, known, err)
		}
	}
}

// A setting the user changed meanwhile is theirs: it stays when the exit node goes off, and the next use starts from it.
func TestLinuxGivesUpASettingTheUserChanged(t *testing.T) {
	d := &fakeDesktop{session: "XDG_CURRENT_DESKTOP=GNOME", gsettings: true, mode: "'none'", url: "''"}
	journal := filepath.Join(t.TempDir(), "j")
	for name, undo := range map[string]func(*Manager) error{
		"off":     func(m *Manager) error { return m.Remove(t.Context()) },
		"restart": func(m *Manager) error { return m.Recover(t.Context()) },
	} {
		if err := d.manager(t, journal).Install(t.Context(), ownPAC); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d.mode = "'none'" // in the desktop's settings; the address stays there
		if err := undo(d.manager(t, journal)); err != nil || d.mode != "'none'" {
			t.Fatalf("%s: %v %+v", name, err, d)
		}
	}
	if err := d.manager(t, journal).Install(t.Context(), ownPAC); err != nil || d.mode != "'auto'" {
		t.Fatalf("used again: %v %+v", err, d)
	}
}
