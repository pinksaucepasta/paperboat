package privateproxyconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const ownPAC = "http://127.0.0.1:17392/proxy-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.pac"

// A proxy or PAC the user or their company set is never touched, on any system.
func TestWindowsLeavesAnotherProxyInPlace(t *testing.T) {
	company := RegistryValue{Exists: true, Kind: 1, Data: []byte("http://wpad.example.test/proxy.pac")}
	for name, registry := range map[string]*fakeRegistry{
		"company PAC":        {interactive: true, value: company},
		"local agent's PAC":  {interactive: true, value: RegistryValue{Exists: true, Kind: 1, Data: []byte("http://127.0.0.1:9000/proxy.pac")}},
		"manual or policy":   {interactive: true, other: true},
		"expandable PAC URL": {interactive: true, value: RegistryValue{Exists: true, Kind: 2, Data: []byte("http://%PROXY%/p.pac")}},
	} {
		before := registry.value
		path := filepath.Join(t.TempDir(), "j")
		manager, _ := New(path, NewWindowsAdapter(registry))
		err := manager.Install(t.Context(), ownPAC)
		if !errors.Is(err, ErrOtherProxy) || !NothingToSet(err) || !reflect.DeepEqual(registry.value, before) || registry.broadcasts != 0 {
			t.Fatalf("%s: err=%v registry=%+v", name, err, registry)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: a journal was written: %v", name, err)
		}
	}
	// It is used as soon as the other proxy is gone, and undone completely.
	registry := &fakeRegistry{interactive: true, value: company}
	manager, _ := New(filepath.Join(t.TempDir(), "j"), NewWindowsAdapter(registry))
	registry.value = RegistryValue{}
	if err := manager.Install(t.Context(), ownPAC); err != nil || string(registry.value.Data) != ownPAC {
		t.Fatalf("install: %v %+v", err, registry.value)
	}
	if err := manager.Remove(t.Context()); err != nil || registry.value.Exists {
		t.Fatalf("remove: %v %+v", err, registry.value)
	}
}

// droppingRegistry loses the first drops written values, as WinINET does in a profile nobody has signed in to.
type droppingRegistry struct {
	*fakeRegistry
	drops int
}

func (r *droppingRegistry) BroadcastInternetSettingsChanged(ctx context.Context) error {
	if r.drops > 0 {
		r.drops--
		r.value = RegistryValue{}
	}
	return r.fakeRegistry.BroadcastInternetSettingsChanged(ctx)
}

func TestWindowsInstallReadsTheSettingBack(t *testing.T) {
	for drops, kept := range map[int]bool{0: true, 1: true, 2: false} {
		registry := &droppingRegistry{&fakeRegistry{interactive: true}, drops}
		manager, _ := New(filepath.Join(t.TempDir(), "j"), NewWindowsAdapter(registry))
		if err := manager.Install(t.Context(), ownPAC); (err == nil) != kept || registry.value.Exists != kept {
			t.Fatalf("%d drops: %v %+v", drops, err, registry.value)
		}
	}
}

// A fixed company proxy counts too: macOS would use the PAC instead of it. Only its service is left alone.
func TestMacLeavesAFixedProxyInPlace(t *testing.T) {
	runner := &macMutationRunner{services: []macService{{Name: "Wi-Fi", Static: true}, {Name: "Ethernet"}}}
	adapter := NewMacOSAdapter(runner)
	adapter.log = &strings.Builder{}
	path := filepath.Join(t.TempDir(), "j")
	manager, _ := New(path, adapter)
	pac := "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"
	if err := manager.Install(t.Context(), pac); err != nil || runner.written["Wi-Fi"] || !runner.services[1].Enabled {
		t.Fatalf("install: %v %+v", err, runner.services)
	}
	// An adapter plugged in later, or one that is gone, does not keep uninstall from undoing the rest.
	runner.services = append(runner.services, macService{Name: "USB LAN"})
	if err := manager.Remove(t.Context()); err != nil || runner.services[1].Enabled || runner.written["USB LAN"] {
		t.Fatalf("remove: %v %+v written=%v", err, runner.services, runner.written)
	}
	only := &macMutationRunner{services: []macService{{Name: "Wi-Fi", Static: true}}}
	manager, _ = New(filepath.Join(t.TempDir(), "j"), NewMacOSAdapter(only))
	if err := manager.Install(t.Context(), pac); !errors.Is(err, ErrOtherProxy) || len(only.written) != 0 {
		t.Fatalf("nothing to manage: %v written=%v", err, only.written)
	}
}

func TestMacRemovedAdapterDoesNotBlockUndo(t *testing.T) {
	runner := &macMutationRunner{services: []macService{{Name: "Wi-Fi"}, {Name: "USB LAN"}}}
	manager, _ := New(filepath.Join(t.TempDir(), "j"), NewMacOSAdapter(runner))
	if err := manager.Install(t.Context(), "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"); err != nil {
		t.Fatal(err)
	}
	runner.services = runner.services[:1]
	if err := manager.Remove(t.Context()); err != nil || runner.services[0].Enabled {
		t.Fatalf("remove: %v %+v", err, runner.services)
	}
}

func TestScutilBrowser(t *testing.T) {
	const scoped = "  __SCOPED__ : <dictionary> {\n    en0 : <dictionary> {\n      HTTPEnable : 1\n    }\n  }\n}\n"
	for output, want := range map[string]Browser{
		"<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac\n" + scoped: BrowserPaperboat,
		"<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://wpad.example.test/p.pac\n}\n":                                                                          BrowserOther,
		"<dictionary> {\n  HTTPSEnable : 1\n  HTTPSProxy : proxy.example.test\n}\n":                                                                                                              BrowserOther,
		"<dictionary> {\n  HTTPEnable : 0\n" + scoped: BrowserUnset,
	} {
		if got := scutilBrowser(output); got != want {
			t.Errorf("%q: %s, want %s", output, got, want)
		}
	}
}

func TestBrowserSettingFromAnAdapter(t *testing.T) {
	set := func(settings string) (Browser, error) {
		registry := &fakeRegistry{interactive: settings != "system", other: settings == "manual"}
		if strings.HasPrefix(settings, "http") {
			registry.value = RegistryValue{Exists: true, Kind: 1, Data: []byte(settings)}
		}
		return adapterBrowser(t.Context(), NewWindowsAdapter(registry), windowsHasPAC)
	}
	for settings, want := range map[string]Browser{"": BrowserUnset, ownPAC: BrowserPaperboat, "http://wpad.example.test/p.pac": BrowserOther, "manual": BrowserOther, "system": BrowserNoDesktop} {
		if got, err := set(settings); err != nil || got != want {
			t.Errorf("%q: %s %v, want %s", settings, got, err, want)
		}
	}
}
