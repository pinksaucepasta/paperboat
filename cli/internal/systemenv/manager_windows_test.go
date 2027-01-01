//go:build windows

package systemenv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// These tests run machineEnvironment against a throwaway HKCU subkey selected
// through its root/path fields, never the real HKCU\Environment; the HKLM key
// is only read (Foreign probes). Everything created here is deleted again, so
// no elevation is needed.

func uniqueSuffix(t *testing.T) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random test suffix: %v", err)
	}
	return hex.EncodeToString(b[:])
}

func testName(t *testing.T, prefix string) string {
	t.Helper()
	return prefix + "_" + strings.ToUpper(uniqueSuffix(t))
}

func testUserManager(t *testing.T) machineEnvironment {
	t.Helper()
	path := `Software\PaperboatCovR3Win17_` + strings.ToUpper(uniqueSuffix(t))
	_ = registry.DeleteKey(registry.CURRENT_USER, path) // a crashed earlier run's leftover, if any
	key, _, err := registry.CreateKey(
		registry.CURRENT_USER, path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("create HKCU test key %s: %v", path, err)
	}
	if err := key.Close(); err != nil {
		t.Fatalf("close HKCU test key %s: %v", path, err)
	}
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, path) })
	return machineEnvironment{root: registry.CURRENT_USER, path: path}
}

// liveCtx is a live budget for one manager call; its deadline also
// caps the call's environment-change broadcast (the product waits at most
// until the deadline), so a hung window cannot stall the suite for 5 s.
func liveCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func testSeed(
	t *testing.T, m machineEnvironment, name string, set func(key registry.Key) error,
) {
	t.Helper()
	key, err := registry.OpenKey(m.root, m.path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test key %s: %v", m.path, err)
	}
	defer key.Close()
	if err := set(key); err != nil {
		t.Fatalf("seed %s in %s: %v", name, m.path, err)
	}
}

func seedString(t *testing.T, m machineEnvironment, name, value string) {
	t.Helper()
	testSeed(t, m, name, func(key registry.Key) error { return key.SetStringValue(name, value) })
}

func seedExpandString(t *testing.T, m machineEnvironment, name, value string) {
	t.Helper()
	testSeed(t, m, name, func(key registry.Key) error {
		return key.SetExpandStringValue(name, value)
	})
}

func seedDWord(t *testing.T, m machineEnvironment, name string, value uint32) {
	t.Helper()
	testSeed(t, m, name, func(key registry.Key) error { return key.SetDWordValue(name, value) })
}

func stringValue(
	t *testing.T, m machineEnvironment, name string,
) (string, uint32, error) {
	t.Helper()
	key, err := registry.OpenKey(m.root, m.path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test key %s: %v", m.path, err)
	}
	defer key.Close()
	return key.GetStringValue(name)
}

func integerValue(
	t *testing.T, m machineEnvironment, name string,
) (uint64, uint32, error) {
	t.Helper()
	key, err := registry.OpenKey(m.root, m.path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test key %s: %v", m.path, err)
	}
	defer key.Close()
	return key.GetIntegerValue(name)
}

func assertString(t *testing.T, m machineEnvironment, name, want string) {
	t.Helper()
	got, _, err := stringValue(t, m, name)
	if err != nil {
		t.Fatalf("%s in %s: %v, want %q", name, m.path, err, want)
	}
	if got != want {
		t.Fatalf("%s in %s = %q, want %q", name, m.path, got, want)
	}
}

func assertDWord(t *testing.T, m machineEnvironment, name string, want uint32) {
	t.Helper()
	got, typ, err := integerValue(t, m, name)
	if err != nil {
		t.Fatalf("%s in %s: %v, want DWORD %d", name, m.path, err, want)
	}
	if typ != registry.DWORD || got != uint64(want) {
		t.Fatalf("%s in %s = %d (type %d), want DWORD %d", name, m.path, got, typ, want)
	}
}

func assertAbsent(t *testing.T, m machineEnvironment, name string) {
	t.Helper()
	key, err := registry.OpenKey(m.root, m.path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open test key %s: %v", m.path, err)
	}
	defer key.Close()
	if _, _, err := key.GetValue(name, nil); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("%s in %s: err=%v, want the value absent", name, m.path, err)
	}
}

// machineValueName discovers a name really present in the machine
// environment, by a read-only probe, for the Foreign present-case.
func machineValueName(t *testing.T) string {
	t.Helper()
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, machineEnvironmentKey, registry.QUERY_VALUE)
	if err != nil {
		t.Skipf("cannot read the machine environment unelevated: %v", err)
	}
	defer key.Close()
	names, err := key.ReadValueNames(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Skip("no machine environment values to probe Foreign against")
	}
	return names[0]
}

// The scope selector is the safety boundary: a plain user (Home set) must land
// in HKCU\Environment and the machine scope in the real machine key. Swapping
// the branches would write machine values where services never see them, or
// make a plain user write HKLM.
func TestHostManagerWindowsScopes(t *testing.T) {
	if machineEnvironmentKey != `SYSTEM\CurrentControlSet\Control\Session Manager\Environment` {
		t.Fatalf("machineEnvironmentKey = %q", machineEnvironmentKey)
	}
	userManager := HostManager(Env{Home: `C:\covr3win17\home`})
	if userManager == nil {
		t.Fatal("user scope: HostManager returned nil")
	}
	user, ok := userManager.(machineEnvironment)
	if !ok {
		t.Fatalf("user scope: HostManager = %T, want machineEnvironment", userManager)
	}
	if user.root != registry.CURRENT_USER || user.path != "Environment" {
		t.Fatalf("user scope = root %v path %q, want HKCU\\Environment", user.root, user.path)
	}

	machineManager := HostManager(Env{})
	if machineManager == nil {
		t.Fatal("machine scope: HostManager returned nil")
	}
	machine, ok := machineManager.(machineEnvironment)
	if !ok {
		t.Fatalf("machine scope: HostManager = %T, want machineEnvironment", machineManager)
	}
	if machine.root != registry.LOCAL_MACHINE || machine.path != machineEnvironmentKey {
		t.Fatalf("machine scope = root %v path %q, want HKLM %q",
			machine.root, machine.path, machineEnvironmentKey)
	}
}

// Foreign protects names Windows or an administrator already set in the
// machine environment: present there reads true, absent false, and the user
// scope never reports foreign (the user's own values are theirs to override).
func TestForeignWindowsManagerNames(t *testing.T) {
	machineManager := HostManager(Env{})
	machine, ok := machineManager.(machineEnvironment)
	if !ok {
		t.Fatal("machine scope: HostManager did not return a machineEnvironment")
	}
	present := machineValueName(t)
	if !machine.Foreign(present) {
		t.Fatalf("Foreign(%q) = false, want true for a name already in the machine environment", present)
	}
	if machine.Foreign(testName(t, "COVR3WIN17ABSENT")) {
		t.Fatal("Foreign reported a unique absent name as present in the machine environment")
	}

	user := testUserManager(t)
	own := testName(t, "COVR3WIN17OWN")
	seedString(t, user, own, "mine")
	if user.Foreign(own) {
		t.Fatalf("user-scope Foreign(%q) = true for a value present in its own key, want false", own)
	}
}

// Set writes through to the selected key, refuses on a spent budget before
// any write, overwrites a changed value, and leaves an identical value
// untouched (observed via its registry type staying EXPAND_SZ).
func TestMachineEnvironmentSetWindowsUserScope(t *testing.T) {
	m := testUserManager(t)
	name := testName(t, "COVR3WIN17SET")
	other := testName(t, "COVR3WIN17SETOTHER")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Set(cancelled, map[string]string{name: "one"}); !errors.Is(err, errManagerSlow) {
		t.Fatalf("Set with a spent budget: %v, want errManagerSlow", err)
	}
	assertAbsent(t, m, name)

	err := m.Set(liveCtx(t), map[string]string{name: "one", other: "other-one"})
	if err != nil {
		t.Fatal(err)
	}
	assertString(t, m, name, "one")
	assertString(t, m, other, "other-one")

	if err := m.Set(liveCtx(t), map[string]string{name: "two"}); err != nil {
		t.Fatal(err)
	}
	assertString(t, m, name, "two")

	// Same string, different type: a Set that rewrote it would store SZ.
	seedExpandString(t, m, other, "other-one")
	if err := m.Set(liveCtx(t), map[string]string{other: "other-one"}); err != nil {
		t.Fatal(err)
	}
	got, typ, err := stringValue(t, m, other)
	if err != nil {
		t.Fatal(err)
	}
	if got != "other-one" || typ != registry.EXPAND_SZ {
		t.Fatalf("same-value Set rewrote %s: got %q type %d, want the EXPAND_SZ value untouched",
			other, got, typ)
	}
}

// UnsetMatching is the uninstall safety property: only a value still hashing
// to one of ours is deleted. An administrator-changed value and a non-string
// (DWORD) value stay, an absent name is done, and a spent budget deletes
// nothing.
func TestUnsetMatchingWindowsKeepsChangedValues(t *testing.T) {
	m := testUserManager(t)
	same := testName(t, "COVR3WIN17MATCHSAME")
	changed := testName(t, "COVR3WIN17MATCHCHANGED")
	dword := testName(t, "COVR3WIN17MATCHDWORD")
	absent := testName(t, "COVR3WIN17MATCHABSENT")
	seedString(t, m, same, "ours-value")
	seedString(t, m, changed, "admin-value")
	seedDWord(t, m, dword, 42)
	hashes := map[string][]string{
		same:    {valueHash("ours-value")},
		changed: {valueHash("ours-original")},
		dword:   {valueHash("42")},
		absent:  {valueHash("gone")},
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.UnsetMatching(cancelled, hashes); !errors.Is(err, errManagerSlow) {
		t.Fatalf("UnsetMatching with a spent budget: %v, want errManagerSlow", err)
	}
	assertString(t, m, same, "ours-value")
	assertString(t, m, changed, "admin-value")
	assertDWord(t, m, dword, 42)

	if err := m.UnsetMatching(liveCtx(t), hashes); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, m, same)
	assertString(t, m, changed, "admin-value")
	assertDWord(t, m, dword, 42)
	assertAbsent(t, m, absent)
}

// Unset deletes the named values, treats an absent name as done (not an
// error), and refuses on a spent budget without deleting anything.
func TestMachineEnvironmentUnsetWindows(t *testing.T) {
	m := testUserManager(t)
	first := testName(t, "COVR3WIN17UNSETFIRST")
	second := testName(t, "COVR3WIN17UNSETSECOND")
	absent := testName(t, "COVR3WIN17UNSETABSENT")
	seedString(t, m, first, "first")
	seedString(t, m, second, "second")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Unset(cancelled, []string{first}); !errors.Is(err, errManagerSlow) {
		t.Fatalf("Unset with a spent budget: %v, want errManagerSlow", err)
	}
	assertString(t, m, first, "first")

	if err := m.Unset(liveCtx(t), []string{first, second, absent}); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, m, first)
	assertAbsent(t, m, second)
}

// sendMessageTimeout points at a missing DLL, so the test fails if the expired-deadline guard is removed instead of
// returning vacuously when no window hangs.
func TestBroadcastEnvironmentChangeExpiredDeadline(t *testing.T) {
	old := sendMessageTimeout
	sendMessageTimeout = windows.NewLazyDLL("paperboat-must-not-be-called.dll").NewProc("NeverCalled")
	t.Cleanup(func() { sendMessageTimeout = old })
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("broadcastEnvironmentChange called sendMessageTimeout with an expired deadline: %v", r)
		}
	}()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
	defer cancel()
	start := time.Now()
	broadcastEnvironmentChange(ctx)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("broadcast with an expired deadline took %s, want an immediate return", took)
	}
}
