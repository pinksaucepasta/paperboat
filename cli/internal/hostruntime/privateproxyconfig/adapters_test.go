package privateproxyconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type call struct {
	name string
	args []string
}
type scriptedRunner struct {
	outputs [][]byte
	errs    []error
	calls   []call
}

func (s *scriptedRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, call{name, append([]string(nil), args...)})
	i := len(s.calls) - 1
	var out []byte
	var err error
	if i < len(s.outputs) {
		out = s.outputs[i]
	}
	if i < len(s.errs) {
		err = s.errs[i]
	}
	return out, err
}

func TestMacSnapshotUsesExactArgvAndSkipsDisabled(t *testing.T) {
	r := &scriptedRunner{outputs: [][]byte{[]byte("An asterisk denotes disabled services.\nWi-Fi\n*VPN\nEthernet\n"), []byte("URL: http://old/p.pac\nEnabled: Yes\n"), []byte("URL: (null)\nEnabled: No\n")}}
	a := NewMacOSAdapter(r)
	raw, err := a.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got macState
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != 2 || got.Services[0].URL != "http://old/p.pac" || got.Services[1].URL != "" || got.Services[1].Enabled {
		t.Fatalf("state=%+v", got)
	}
	want := call{networksetup, []string{"-getautoproxyurl", "Wi-Fi"}}
	if !reflect.DeepEqual(r.calls[1], want) {
		t.Fatalf("call=%+v", r.calls[1])
	}
}

func TestMacMatchesIgnoresRetainedURLOnlyWhenProxyIsDisabled(t *testing.T) {
	want, _ := json.Marshal(macState{Services: []macService{{Name: "Wi-Fi", Enabled: false}}})
	r := &scriptedRunner{outputs: [][]byte{[]byte("Wi-Fi\n"), []byte("URL: http://127.0.0.1:56837/proxy.pac\nEnabled: No\n")}}
	matched, err := NewMacOSAdapter(r).Matches(context.Background(), want)
	if err != nil || !matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}

	want, _ = json.Marshal(macState{Services: []macService{{Name: "Wi-Fi", URL: "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", Enabled: true}}})
	r = &scriptedRunner{outputs: [][]byte{[]byte("Wi-Fi\n"), []byte("URL: http://127.0.0.1:17391/b.pac\nEnabled: Yes\n")}}
	matched, err = NewMacOSAdapter(r).Matches(context.Background(), want)
	if err != nil || matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
}

func TestLinuxRequiresADesktopSessionBus(t *testing.T) {
	r := &scriptedRunner{}
	a := NewLinuxAdapter(r, func(string) string { return "" })
	a.isBus = func(string) bool { return false }
	if _, err := a.Snapshot(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err=%v", err)
	}
	if err := a.Install(context.Background(), nil, "http://127.0.0.1:1/a.pac"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("install err=%v", err)
	}
	if len(r.calls) != 0 {
		t.Fatal("ran gsettings without a session bus")
	}
}

// hostd's worker has a fresh environment: the session bus is found at systemd's place for the user, and every
// gsettings call runs on it.
func TestLinuxFindsTheSessionBusAndWritesOnIt(t *testing.T) {
	env := map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"}
	r := &scriptedRunner{outputs: [][]byte{[]byte("HOME=/home/u\nXDG_CURRENT_DESKTOP=ubuntu:GNOME\n"), []byte("true\n"), nil, nil}}
	a := NewLinuxAdapter(r, func(key string) string { return env[key] })
	a.isBus = func(path string) bool { return path == "/run/user/1000/bus" }
	if err := a.Install(context.Background(), nil, "http://127.0.0.1:1/a.pac"); err != nil {
		t.Fatal(err)
	}
	bus := "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"
	want := []call{
		{envCommand, []string{bus, "XDG_RUNTIME_DIR=/run/user/1000", systemctl, "--user", "show-environment"}},
		{envCommand, []string{bus, gsettings, "writable", gnomeProxySchema, "mode"}},
		{envCommand, []string{bus, gsettings, "set", gnomeProxySchema, "autoconfig-url", `"http://127.0.0.1:1/a.pac"`}},
		{envCommand, []string{bus, gsettings, "set", gnomeProxySchema, "mode", "'auto'"}},
	}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls=%+v", r.calls)
	}
	// A lingering user has a bus but no desktop: nothing is written.
	r = &scriptedRunner{outputs: [][]byte{[]byte("HOME=/home/u\n")}}
	a.runner = r
	if err := a.Install(context.Background(), nil, "http://127.0.0.1:1/a.pac"); !errors.Is(err, ErrUnsupported) || len(r.calls) != 1 {
		t.Fatalf("no desktop: err=%v calls=%+v", err, r.calls)
	}
	// A bus the environment names wins; a session without the GNOME proxy setting is no desktop to configure.
	env["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=/tmp/other-bus"
	env["XDG_CURRENT_DESKTOP"] = "KDE"
	r = &scriptedRunner{outputs: [][]byte{[]byte("false\n")}}
	a.runner = r
	if err := a.Install(context.Background(), nil, "http://127.0.0.1:1/a.pac"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err=%v", err)
	}
	if len(r.calls) != 1 || r.calls[0].args[0] != "DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/other-bus" {
		t.Fatalf("calls=%+v", r.calls)
	}
}

type fakeRegistry struct {
	interactive bool
	value       RegistryValue
	broadcasts  int
	other       bool
}

func (r *fakeRegistry) OtherProxy(context.Context) (bool, error)                { return r.other, nil }
func (r *fakeRegistry) PersonalUser(context.Context) (bool, error)              { return r.interactive, nil }
func (r *fakeRegistry) GetAutoConfigURL(context.Context) (RegistryValue, error) { return r.value, nil }
func (r *fakeRegistry) SetAutoConfigURL(_ context.Context, v RegistryValue) error {
	r.value = v
	return nil
}
func (r *fakeRegistry) BroadcastInternetSettingsChanged(context.Context) error {
	r.broadcasts++
	return nil
}
func TestWindowsPreservesMissingValueAndRejectsSystem(t *testing.T) {
	r := &fakeRegistry{interactive: true}
	a := NewWindowsAdapter(r)
	raw, err := a.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Install(context.Background(), raw, "http://127.0.0.1:1/a.pac"); err != nil {
		t.Fatal(err)
	}
	if err := a.Restore(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if r.value.Exists || r.broadcasts != 2 {
		t.Fatalf("registry=%+v broadcasts=%d", r.value, r.broadcasts)
	}
	r.interactive = false
	if _, err := a.Snapshot(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err=%v", err)
	}
}

func TestMacRefreshTransitionOwnershipRejectsExternalInterface(t *testing.T) {
	prior, _ := json.Marshal(macState{Services: []macService{{Name: "Wi-Fi"}, {Name: "Ethernet"}}})
	for _, external := range []bool{false, true} {
		last := "http://127.0.0.1:17391/new.pac"
		if external {
			last = "http://external/pac"
		}
		r := &scriptedRunner{outputs: [][]byte{[]byte("Wi-Fi\nEthernet\n"), []byte("URL: http://127.0.0.1:17391/old.pac\nEnabled: Yes\n"), []byte("URL: " + last + "\nEnabled: Yes\n")}}
		owned, err := NewMacOSAdapter(r).OwnsTransition(context.Background(), prior, "http://127.0.0.1:17391/old.pac", "http://127.0.0.1:17391/new.pac")
		if err != nil || owned == external {
			t.Fatalf("external=%v owned=%v err=%v", external, owned, err)
		}
	}
	// An interface whose company PAC Paperboat left alone at install is neither Paperboat's nor drift.
	prior, _ = json.Marshal(macState{Services: []macService{{Name: "Wi-Fi"}, {Name: "Ethernet", URL: "http://external/pac", Enabled: true}}})
	r := &scriptedRunner{outputs: [][]byte{[]byte("Wi-Fi\nEthernet\n"), []byte("URL: http://127.0.0.1:17391/old.pac\nEnabled: Yes\n"), []byte("URL: http://external/other.pac\nEnabled: Yes\n")}}
	owned, err := NewMacOSAdapter(r).OwnsTransition(context.Background(), prior, "http://127.0.0.1:17391/old.pac", "http://127.0.0.1:17391/new.pac")
	if err != nil || !owned {
		t.Fatalf("skipped interface flagged: owned=%v err=%v", owned, err)
	}
}

// macMutationRunner models two network interfaces and a failure after the first
// interface changes, so Manager exercises the real adapter's partial writes.
type macMutationRunner struct {
	services []macService
	failURL  string
	external bool
	written  map[string]bool       // services that got a -set* command
	flip     map[string]macService // a service's state after its first read
}

func (r *macMutationRunner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if args[0] == "-listallnetworkservices" {
		var names []string
		for _, s := range r.services {
			names = append(names, s.Name)
		}
		return []byte(strings.Join(names, "\n") + "\n"), nil
	}
	if strings.HasPrefix(args[0], "-set") {
		if r.written == nil {
			r.written = map[string]bool{}
		}
		r.written[args[1]] = true
	}
	if args[0] == "-l" { // osascript with clearMacPAC
		for i := range r.services {
			if r.services[i].Name == args[4] {
				r.services[i].URL = ""
			}
		}
		return nil, nil
	}
	for i := range r.services {
		s := &r.services[i]
		if s.Name != args[1] {
			continue
		}
		switch args[0] {
		case "-getautoproxyurl":
			enabled := "No"
			if s.Enabled {
				enabled = "Yes"
			}
			out := []byte("URL: " + s.URL + "\nEnabled: " + enabled + "\n")
			if next, ok := r.flip[s.Name]; ok {
				*s = next
				delete(r.flip, s.Name)
			}
			return out, nil
		case "-getwebproxy":
			if s.Static {
				return []byte("Enabled: Yes\nServer: proxy.example.test\nPort: 3128\nAuthenticated Proxy Enabled: 0\n"), nil
			}
		case "-setautoproxyurl":
			if s.Name == "Ethernet" && args[2] == r.failURL {
				if r.external {
					s.URL = "http://user.example/proxy.pac"
				}
				return nil, errors.New("network service write failed")
			}
			s.URL = args[2]
		case "-setautoproxystate":
			s.Enabled = args[2] == "on"
		}
		return nil, nil
	}
	return nil, errors.New("unknown network service")
}

func TestManagerMacPartialRefreshRollbackAndExternalChange(t *testing.T) {
	for _, external := range []bool{false, true} {
		t.Run(map[bool]string{false: "rollback", true: "external"}[external], func(t *testing.T) {
			ctx := context.Background()
			prior := []macService{{Name: "Wi-Fi", URL: "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", Enabled: true}, {Name: "Ethernet", URL: "http://prior.example/b", Enabled: false}}
			r := &macMutationRunner{services: append([]macService(nil), prior...)}
			m, _ := New(filepath.Join(t.TempDir(), "j"), NewMacOSAdapter(r))
			// The guard only installs the first (its one URL); second exercises Manager.Refresh, which macOS never calls.
			first, second := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", "http://127.0.0.1:17391/second.pac"
			if err := m.Install(ctx, first); err != nil {
				t.Fatal(err)
			}
			r.failURL, r.external = second, external
			err := m.Refresh(ctx, second)
			if err == nil {
				t.Fatal("partial write unexpectedly succeeded")
			}
			if external {
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("refresh=%v", err)
				}
				if r.services[0].URL != second || r.services[1].URL != "http://user.example/proxy.pac" {
					t.Fatalf("external change overwritten: %+v", r.services)
				}
				if err := m.Recover(ctx); !errors.Is(err, ErrConflict) {
					t.Fatalf("recover=%v", err)
				}
				return
			}
			for _, s := range r.services {
				if !s.Enabled || s.URL != first {
					t.Fatalf("failed refresh lost previous PAC: %+v", r.services)
				}
			}
			r.failURL = ""
			if err := m.Refresh(ctx, second); err != nil {
				t.Fatal(err)
			}
			if err := m.Remove(ctx); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.services, prior) {
				t.Fatalf("original network settings lost: %+v", r.services)
			}
		})
	}
}

func TestManagerMacInterruptedOriginalRestorationRecovery(t *testing.T) {
	for _, external := range []bool{false, true} {
		t.Run(map[bool]string{false: "recover", true: "external"}[external], func(t *testing.T) {
			ctx := context.Background()
			prior := []macService{{Name: "Wi-Fi", URL: "http://prior.example/a", Enabled: false}, {Name: "Ethernet", URL: "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", Enabled: true}}
			r := &macMutationRunner{services: append([]macService(nil), prior...)}
			path := filepath.Join(t.TempDir(), "j")
			m, _ := New(path, NewMacOSAdapter(r))
			// The guard only installs the first (its one URL); second exercises Manager.Refresh, which macOS never calls.
			first, second := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", "http://127.0.0.1:17391/second.pac"
			if err := m.Install(ctx, first); err != nil {
				t.Fatal(err)
			}
			if err := m.Refresh(ctx, second); err != nil {
				t.Fatal(err)
			}
			r.failURL = prior[1].URL
			if err := m.Remove(ctx); err == nil {
				t.Fatal("expected interrupted original restoration")
			}
			if r.services[0] != prior[0] || r.services[1].URL != second {
				t.Fatalf("did not exercise partial original restore: %+v", r.services)
			}
			j, err := m.read()
			if err != nil || j.Phase != "restoring" {
				t.Fatalf("journal=%+v err=%v", j, err)
			}
			restarted, _ := New(path, NewMacOSAdapter(r))
			r.failURL = ""
			if external {
				r.services[1].URL = "http://user.example/changed"
				before := append([]macService(nil), r.services...)
				if err := restarted.Recover(ctx); !errors.Is(err, ErrConflict) {
					t.Fatalf("recover=%v", err)
				}
				if !reflect.DeepEqual(r.services, before) {
					t.Fatalf("external state overwritten: %+v", r.services)
				}
				return
			}
			if err := restarted.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.services, prior) {
				t.Fatalf("original proxy state lost: %+v", r.services)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("restoration journal remained: %v", err)
			}
		})
	}
}

func TestAdaptersPreserveSnapshotParserCausesWithoutPrivateText(t *testing.T) {
	adapters := []Adapter{NewLinuxAdapter(&scriptedRunner{}, func(string) string { return "GNOME" }), NewMacOSAdapter(&scriptedRunner{}), NewWindowsAdapter(&fakeRegistry{interactive: true})}
	for _, adapter := range adapters {
		t.Run(adapter.Name(), func(t *testing.T) {
			err := adapter.Restore(t.Context(), json.RawMessage(`{"private-proxy-payload":`))
			var parser *json.SyntaxError
			if !errors.As(err, &parser) {
				t.Fatal("original snapshot parser cause lost")
			}
			if strings.Contains(err.Error(), "private-proxy-payload") {
				t.Fatal("snapshot content exposed")
			}
		})
	}
	runner := &scriptedRunner{outputs: [][]byte{[]byte("private-network-service\n"), []byte("URL: http://private-proxy-payload/pac\nEnabled: Unexpected\n")}}
	if _, err := NewMacOSAdapter(runner).Snapshot(t.Context()); err == nil {
		t.Fatal("invalid state accepted")
	} else if strings.Contains(err.Error(), "private-network-service") {
		t.Fatal("private service name exposed")
	}
}

// A company PAC that is already enabled is never replaced: the machine would go DIRECT, which a TLS-inspecting
// company firewall blocks. Services without a PAC, or with Paperboat's own, are managed and restored.
func TestManagerMacLeavesCompanyPACInPlace(t *testing.T) {
	ctx := t.Context()
	pac := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"
	company := macService{Name: "Wi-Fi", URL: "http://127.0.0.1:8899/proxy.pac", Enabled: true}
	prior := []macService{company, {Name: "Ethernet", URL: "http://old.example/p.pac", Enabled: false}, {Name: "USB", URL: pac, Enabled: true}}
	priorRaw, _ := json.Marshal(macState{Services: prior})
	r := &macMutationRunner{services: append([]macService(nil), prior...)}
	adapter := NewMacOSAdapter(r)
	var log bytes.Buffer
	adapter.log = &log
	m, _ := New(filepath.Join(t.TempDir(), "j"), adapter)
	for range 2 { // the second install finds its applied journal still owned and changes nothing
		if err := m.Install(ctx, pac); err != nil {
			t.Fatal(err)
		}
	}
	managed := []macService{company, {Name: "Ethernet", URL: pac, Enabled: true}, {Name: "USB", URL: pac, Enabled: true}}
	if !reflect.DeepEqual(r.services, managed) || r.written["Wi-Fi"] || !r.written["Ethernet"] || !r.written["USB"] {
		t.Fatalf("services=%+v written=%v", r.services, r.written)
	}
	if got := log.String(); got != "private temporary tunnel system proxy: company PAC left in place on Wi-Fi\n" {
		t.Fatalf("log=%q", got)
	}

	// The company may change its PAC; that service is still neither Paperboat's nor drift.
	r.services[0].URL = "http://127.0.0.1:8899/other.pac"
	company = r.services[0]
	if err := m.Install(ctx, pac); err != nil {
		t.Fatal(err)
	}
	for name, owns := range map[string]func() (bool, error){
		"Owns":            func() (bool, error) { return adapter.Owns(ctx, priorRaw, pac) },
		"OwnsTransition":  func() (bool, error) { return adapter.OwnsTransition(ctx, priorRaw, pac, pac) },
		"OwnsRestoration": func() (bool, error) { return adapter.OwnsRestoration(ctx, priorRaw, pac, "") },
	} {
		if owned, err := owns(); err != nil || !owned {
			t.Fatalf("%s=%v err=%v", name, owned, err)
		}
	}
	// A managed service the user later points at a company PAC is drift: Paperboat must not overwrite it.
	r.services[1] = macService{Name: "Ethernet", URL: "http://corp.example/p.pac", Enabled: true}
	if owned, err := adapter.Owns(ctx, priorRaw, pac); err != nil || owned {
		t.Fatalf("drift accepted: owned=%v err=%v", owned, err)
	}
	r.services[1] = managed[1]

	r.written = nil
	if err := m.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	restored := []macService{company, {Name: "Ethernet", URL: "http://old.example/p.pac", Enabled: false}, {Name: "USB", URL: pac, Enabled: true}}
	if !reflect.DeepEqual(r.services, restored) || r.written["Wi-Fi"] {
		t.Fatalf("restore: services=%+v written=%v", r.services, r.written)
	}
	if matched, err := adapter.Matches(ctx, priorRaw); err != nil || !matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
	if strings.Count(log.String(), "\n") != 1 {
		t.Fatalf("log=%q", log.String())
	}
}

// Only the guard's exact URL is Paperboat's: a company agent may serve its PAC on the same loopback port.
func TestManagerMacOwnsOnlyTheExactGuardPAC(t *testing.T) {
	ctx := t.Context()
	pac := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"
	prior := []macService{
		{Name: "A", URL: "http://127.0.0.1:17391/company.pac", Enabled: true},
		{Name: "B", URL: "http://user@127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac", Enabled: true},
		{Name: "C", URL: "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac?x=1", Enabled: true},
		{Name: "D", URL: pac, Enabled: true},
	}
	r := &macMutationRunner{services: append([]macService(nil), prior...)}
	adapter := NewMacOSAdapter(r)
	var log bytes.Buffer
	adapter.log = &log
	m, _ := New(filepath.Join(t.TempDir(), "j"), adapter)
	if err := m.Install(ctx, pac); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.services, prior) || r.written["A"] || r.written["B"] || r.written["C"] || !r.written["D"] {
		t.Fatalf("services=%+v written=%v", r.services, r.written)
	}
	if got := log.String(); got != "private temporary tunnel system proxy: company PAC left in place on A, B, C\n" {
		t.Fatalf("log=%q", got)
	}
	r.written = nil
	if err := m.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.services, prior) || r.written["A"] || r.written["B"] || r.written["C"] {
		t.Fatalf("restore: services=%+v written=%v", r.services, r.written)
	}
}

// The journal's snapshot alone decides what Paperboat manages: a company PAC turned off right after it was read is
// still left alone, so uninstall has nothing to undo there. An enabled auto-proxy with no URL is the user's too.
func TestManagerMacInstallsFromTheJournaledSnapshot(t *testing.T) {
	ctx := t.Context()
	pac := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"
	turnedOff := macService{Name: "Wi-Fi", URL: "http://127.0.0.1:8899/proxy.pac", Enabled: false}
	noURL := macService{Name: "Thunderbolt", Enabled: true}
	r := &macMutationRunner{
		services: []macService{{Name: "Wi-Fi", URL: turnedOff.URL, Enabled: true}, noURL, {Name: "Ethernet"}, {Name: "USB", URL: strings.ReplaceAll(pac, "aaaa", "bbbb")}},
		flip:     map[string]macService{"Wi-Fi": turnedOff},
	}
	adapter := NewMacOSAdapter(r)
	var log bytes.Buffer
	adapter.log = &log
	m, _ := New(filepath.Join(t.TempDir(), "j"), adapter)
	if err := m.Install(ctx, pac); err != nil {
		t.Fatal(err)
	}
	managed := []macService{turnedOff, noURL, {Name: "Ethernet", URL: pac, Enabled: true}, {Name: "USB", URL: pac, Enabled: true}}
	if !reflect.DeepEqual(r.services, managed) || r.written["Wi-Fi"] || r.written["Thunderbolt"] || !r.written["Ethernet"] {
		t.Fatalf("services=%+v written=%v", r.services, r.written)
	}
	if got := log.String(); got != "private temporary tunnel system proxy: company PAC left in place on Wi-Fi, Thunderbolt\n" {
		t.Fatalf("log=%q", got)
	}
	r.written = nil
	if err := m.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	restored := []macService{turnedOff, noURL, {Name: "Ethernet"}, {Name: "USB"}} // no PAC address of Paperboat's, old or new
	if !reflect.DeepEqual(r.services, restored) || r.written["Wi-Fi"] || r.written["Thunderbolt"] {
		t.Fatalf("restore: services=%+v written=%v", r.services, r.written)
	}
}
