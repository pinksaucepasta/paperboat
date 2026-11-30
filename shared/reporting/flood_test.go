package reporting

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

func testGuard(path string, clock *time.Time) *FloodGuard {
	g := NewFloodGuard(path)
	g.now = func() time.Time { return *clock }
	return g
}

func TestFloodGuardSendsBurstThenOnePerHourWithSuppressedCount(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	for i := 0; i < floodBurst; i++ {
		if ok, n := g.Admit("a"); !ok || n != 0 {
			t.Fatalf("burst %d: ok=%v suppressed=%d", i, ok, n)
		}
	}
	for i := 0; i < 5; i++ {
		now = now.Add(5 * time.Second) // a daemon restarted every 5 s
		if ok, _ := g.Admit("a"); ok {
			t.Fatalf("repeat %d passed", i)
		}
	}
	if ok, _ := g.Admit("b"); !ok {
		t.Fatal("another fault was held back by the first")
	}
	now = now.Add(time.Hour)
	if ok, n := g.Admit("a"); !ok || n != 5 {
		t.Fatalf("after an hour: ok=%v suppressed=%d, want true 5", ok, n)
	}
	if ok, n := g.Admit("a"); ok || n != 0 {
		t.Fatalf("second in the same hour passed: %v %d", ok, n)
	}
}

func TestFloodGuardHourlyBudgetCoversAllFaults(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	sent := 0
	for i := 0; i < 200; i++ {
		if ok, _ := g.Admit(string(rune('A' + i%50))); ok {
			sent++
		}
	}
	if sent != floodBudget {
		t.Fatalf("sent %d in one hour, want the budget %d", sent, floodBudget)
	}
}

func TestFloodGuardStateSurvivesRestartAndBadFiles(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	path := filepath.Join(t.TempDir(), "flood.json")
	sent := 0
	for process := 0; process < 20; process++ { // a crash-loop: a new process each time
		if ok, _ := testGuard(path, &now).Admit("loop"); ok {
			sent++
		}
		now = now.Add(5 * time.Second)
	}
	if sent != floodBurst {
		t.Fatalf("crash-loop sent %d, want %d", sent, floodBurst)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) { // Windows has no 0600
		t.Fatalf("state file: %v %v", info, err)
	}
	for _, bad := range []string{"not json", `{"keys":{"x":null}}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, _ := testGuard(path, &now).Admit("fresh"); !ok {
			t.Fatalf("corrupt state %q blocked reporting", bad)
		}
	}
	// An unwritable location (read-only file system) only costs persistence.
	g := testGuard(filepath.Join(t.TempDir(), "missing", "flood.json"), &now)
	for i := 0; i < floodBurst; i++ {
		if ok, _ := g.Admit("ro"); !ok {
			t.Fatal("unwritable state path blocked reporting")
		}
	}
	if ok, _ := g.Admit("ro"); ok {
		t.Fatal("in-memory limit lost when the file cannot be written")
	}
}

func TestFloodGuardRemembersBoundedKeys(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	for i := 0; i < 3*floodKeys; i++ {
		now = now.Add(time.Second)
		g.Admit(string(rune(0x100 + i)))
	}
	if len(g.state.Keys) > floodKeys {
		t.Fatalf("%d keys kept", len(g.state.Keys))
	}
	var nilGuard *FloodGuard
	if ok, _ := nilGuard.Admit("x"); !ok {
		t.Fatal("nil guard must admit")
	}
}

func TestSuppressedCountSurvivesEventSanitizing(t *testing.T) {
	event := &sentry.Event{Tags: map[string]string{"operation": "service_lifecycle", "outcome": "failed", "stage": "unknown", "code": "internal_failure", "cause": "internal", "error_type": "Error", "support_reference": Reference(), "suppressed_events": "17"}}
	if out := sanitizeEnvironment(event, "paperboat-edge", "paperboat-edge:1", "production"); out != nil && out.Tags["suppressed_events"] != "17" {
		t.Fatalf("tags %v", out.Tags)
	}
	event.Tags["suppressed_events"] = "secret"
	if out := sanitizeEnvironment(event, "paperboat-edge", "paperboat-edge:1", "production"); out != nil && out.Tags["suppressed_events"] != "" {
		t.Fatal("unvalidated suppressed_events exported")
	}
}

func TestFloodGuardCountsWhatItHeldBack(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	for range floodBurst + 4 {
		g.Admit("a")
	}
	now = now.Add(time.Hour)
	g.Admit("a") // sent: the total does not go down
	if got := g.Suppressed(); got != 4 {
		t.Fatalf("suppressed=%d, want 4", got)
	}
	var none *FloodGuard
	if none.Suppressed() != 0 {
		t.Fatal("a missing guard held events back")
	}
}

// A device stuck in an error loop, restarted every few seconds by its service manager and failing at many places,
// sends no more than the hourly allowances in any hour.
func TestStuckDeviceSendsAtMostTheHourlyCapInAnyHour(t *testing.T) {
	const hours, step = 3, 2 // simulated hours, seconds between loop turns
	path := filepath.Join(t.TempDir(), "flood.json")
	now := time.Unix(1_000_000, 0)
	var logSent, faultSent []int64
	g := testGuard(path, &now)
	for turn := 0; turn < hours*3600/step; turn++ {
		if turn%5 == 0 {
			g = testGuard(path, &now) // a new process
		}
		// One call site fails every turn, and the rest rotate through more places than the guard remembers.
		for _, key := range []string{"loop.go:1", "loop.go:" + strconv.Itoa(2+turn%(2*floodKeys))} {
			if ok, _ := g.AdmitLog(key, 0); ok {
				logSent = append(logSent, now.Unix())
			}
		}
		for _, key := range []string{"fault", "fault-" + strconv.Itoa(turn%(2*floodKeys))} {
			if ok, _ := g.Admit(key); ok {
				faultSent = append(faultSent, now.Unix())
			}
		}
		now = now.Add(step * time.Second)
	}
	mostInAnHour := func(sent []int64) (most int) {
		first := 0
		for last := range sent {
			for sent[last]-sent[first] >= 3600 {
				first++
			}
			most = max(most, last-first+1)
		}
		return most
	}
	all := append(append([]int64(nil), logSent...), faultSent...)
	slices.Sort(all)
	for name, check := range map[string]struct {
		sent []int64
		cap  int
	}{"log events": {logSent, logHourlyEvents}, "explicit reports": {faultSent, explicitHourlyEvents}, "all events": {all, floodHourlyEvents}} {
		most := mostInAnHour(check.sent)
		t.Logf("%s: %d in %d hours, at most %d in one hour (cap %d)", name, len(check.sent), hours, most, check.cap)
		if most > check.cap {
			t.Errorf("%s: %d in one hour, cap %d", name, most, check.cap)
		}
		if len(check.sent) < check.cap {
			t.Errorf("%s: only %d sent in %d hours: the limit blocks reporting", name, len(check.sent), hours)
		}
	}
}

// One call site gets Tailscale's burst and refill, and the count of what was held back with the next event.
func TestLogCallSiteGetsABurstThenOneInTenMinutesWithTheCountHeldBack(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	var at []int
	calls, accounted := 0, 0
	for second := 0; second < 3600; second++ {
		ok, held := g.AdmitLog("server.go:42", 0)
		calls++
		if ok {
			at = append(at, second)
			accounted += 1 + int(held)
			if accounted != calls {
				t.Fatalf("at %ds: %d calls, %d sent or counted as held back", second, calls, accounted)
			}
		}
		now = now.Add(time.Second)
	}
	// The burst, then one each ten minutes (a second of float rounding aside).
	want := []int{0, 1, 2, 600, 1200, 1800, 2400, 3000}
	if !slices.EqualFunc(at, want, func(got, want int) bool { return got >= want && got <= want+8 }) {
		t.Fatalf("sent at %v seconds, want %v", at, want)
	}
}

func TestRecordsHeldBackEarlierJoinTheCount(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g := testGuard("", &now)
	for range floodBurst {
		g.AdmitLog("a", 0)
	}
	if ok, _ := g.AdmitLog("a", 7); ok {
		t.Fatal("the burst was exceeded")
	}
	now = now.Add(10 * time.Minute)
	if ok, held := g.AdmitLog("a", 2); !ok || held != 7+1+2 {
		t.Fatalf("ok=%v held=%d want 10", ok, held)
	}
}
