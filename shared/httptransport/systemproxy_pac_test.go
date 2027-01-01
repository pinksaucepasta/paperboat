package httptransport

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestParsePACAnswer(t *testing.T) {
	cases := map[string]string{
		"PROXY p.corp:8080; DIRECT":           "http://p.corp:8080",
		"DIRECT; PROXY p.corp:8080":           "",
		"proxy 10.0.0.1:3128":                 "http://10.0.0.1:3128",
		"HTTPS s.corp:443; PROXY p.corp:8080": "http://p.corp:8080",
		"SOCKS5 s.corp:1080":                  "",
		"PROXY p.corp; PROXY [::1]:3128":      "http://[::1]:3128",
		"PROXY p.corp:0; PROXY q.corp:70000":  "",
		"PROXY u@p.corp:8080":                 "",
		"":                                    "",
	}
	for answer, want := range cases {
		got := ""
		if proxy := parsePACAnswer(answer); proxy != nil {
			got = proxy.String()
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
}

func TestWinHTTPAnswer(t *testing.T) {
	cases := []struct{ list, scheme, want string }{
		{"p.corp:8080", "https", "PROXY p.corp:8080"},
		{"p.corp:8080;q.corp:3128", "https", "PROXY p.corp:8080; PROXY q.corp:3128"},
		{"http=a.corp:80;https=b.corp:443", "https", "PROXY b.corp:443"},
		{"http=a.corp:80", "https", "DIRECT"},
		{"http://p.corp:8080", "http", "PROXY p.corp:8080"},
		{"https://tls.corp:443", "https", "HTTPS tls.corp:443"},
		{"", "https", "DIRECT"},
	}
	for _, c := range cases {
		if got := winHTTPAnswer(c.list, c.scheme); got != c.want {
			t.Errorf("%q/%s: got %q, want %q", c.list, c.scheme, got, c.want)
		}
	}
}

func withPACEvaluator(t *testing.T, evaluate func(context.Context, ProxySnapshot, *url.URL) (string, error)) {
	t.Helper()
	previous, previousTimeout, previousCold, previousRetry, previousResolvable := pacEvaluate, pacTimeout, pacColdTimeout, pacRetryInterval, wpadResolvable
	wpadResolvable = func(context.Context) bool { return true }
	pacEvaluate = evaluate
	pacState.Lock()
	pacState.entries, pacState.generation = nil, 0
	pacState.Unlock()
	t.Cleanup(func() {
		pacEvaluate, pacTimeout, pacColdTimeout, pacRetryInterval, wpadResolvable = previous, previousTimeout, previousCold, previousRetry, previousResolvable
		pacState.Lock()
		pacState.entries, pacState.generation = nil, 0
		pacState.Unlock()
	})
}

func proxyFor(t *testing.T, snapshot ProxySnapshot, target string) string {
	t.Helper()
	proxy, _, err := proxyFunction(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, target, nil)
	value, err := proxy(request)
	if err != nil {
		t.Fatal(err)
	}
	if value == nil {
		return ""
	}
	return value.String()
}

func TestPACOnlySnapshotUsesOSAnswerAndCachesPerHost(t *testing.T) {
	var calls atomic.Int32
	withPACEvaluator(t, func(_ context.Context, snapshot ProxySnapshot, target *url.URL) (string, error) {
		calls.Add(1)
		if snapshot.PACURL != "http://wpad.corp/proxy.pac" {
			t.Errorf("PAC URL %q", snapshot.PACURL)
		}
		if target.Hostname() == "intranet.corp" {
			return "DIRECT", nil
		}
		return "PROXY p.corp:8080; DIRECT", nil
	})
	snapshot := withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://wpad.corp/proxy.pac", NoProxy: ".skip.test"})
	if got := proxyFor(t, snapshot, "https://api.example.test/v1"); got != "http://p.corp:8080" {
		t.Fatalf("api: %q", got)
	}
	if got := proxyFor(t, snapshot, "https://api.example.test/v2"); got != "http://p.corp:8080" || calls.Load() != 1 {
		t.Fatalf("cached: %q after %d calls", got, calls.Load())
	}
	if got := proxyFor(t, snapshot, "https://intranet.corp/"); got != "" {
		t.Fatalf("intranet: %q", got)
	}
	if got := proxyFor(t, snapshot, "https://x.skip.test/"); got != "" || calls.Load() != 2 {
		t.Fatalf("NO_PROXY host went to PAC: %q, %d calls", got, calls.Load())
	}
	for _, local := range []string{"http://127.0.0.1:17391/healthz", "http://localhost:8080/", "http://[::1]:9/", "http://app.localhost/"} {
		if got := proxyFor(t, snapshot, local); got != "" || calls.Load() != 2 {
			t.Fatalf("loopback %s went to PAC: %q, %d calls", local, got, calls.Load())
		}
	}
}

func TestPACFailureGoesDirectThenBacksOffAndKeepsLastGood(t *testing.T) {
	fail := atomic.Bool{}
	var calls atomic.Int32
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		calls.Add(1)
		if fail.Load() {
			return "", errors.New("script download failed")
		}
		return "PROXY p.corp:8080", nil
	})
	snapshot := withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://wpad.corp/proxy.pac"})
	fail.Store(true)
	if got := proxyFor(t, snapshot, "https://a.example.test/"); got != "" {
		t.Fatalf("failed PAC should go direct, got %q", got)
	}
	if got := proxyFor(t, snapshot, "https://b.example.test/"); got != "" || calls.Load() != 1 {
		t.Fatalf("backoff: %q after %d calls", got, calls.Load())
	}
	// A good answer, then expiry plus a failure: the last good answer stays.
	pacState.Lock()
	pacState.failedUntil = time.Time{}
	pacState.Unlock()
	fail.Store(false)
	if got := proxyFor(t, snapshot, "https://a.example.test/"); got != "http://p.corp:8080" {
		t.Fatalf("good: %q", got)
	}
	pacState.Lock()
	entry := pacState.entries["https://a.example.test"]
	entry.at = time.Now().Add(-time.Hour)
	pacState.entries["https://a.example.test"] = entry
	pacState.Unlock()
	fail.Store(true)
	if got := proxyFor(t, snapshot, "https://a.example.test/"); got != "http://p.corp:8080" {
		t.Fatalf("last good lost: %q", got)
	}
}

func TestPACTimeoutBacksOffAndLateAnswerFillsCache(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	var seen atomic.Value
	withPACEvaluator(t, func(_ context.Context, _ ProxySnapshot, target *url.URL) (string, error) {
		calls.Add(1)
		seen.Store(target.String())
		<-release
		return "PROXY p.corp:8080", nil
	})
	pacTimeout, pacColdTimeout = 50*time.Millisecond, 50*time.Millisecond
	snapshot := withGeneration(ProxySnapshot{AutoDetect: true})
	started := time.Now()
	if got := proxyFor(t, snapshot, "https://a.example.test/secret/path?q=1"); got != "" {
		t.Fatalf("timeout should go direct, got %q", got)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("waited %v", elapsed)
	}
	if got := proxyFor(t, snapshot, "https://a.example.test/"); got != "" || calls.Load() != 1 {
		t.Fatalf("no backoff after timeout: %q, %d calls", got, calls.Load())
	}
	if got := seen.Load(); got != "https://a.example.test/" {
		t.Fatalf("PAC saw %q, want only scheme://host/", got)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for proxyFor(t, snapshot, "https://a.example.test/") != "http://p.corp:8080" {
		if time.Now().After(deadline) {
			t.Fatal("late answer never reached the cache")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d evaluations, want 1", calls.Load())
	}
}

func TestPACAnswerForOldSettingIsDropped(t *testing.T) {
	release := make(chan struct{})
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		<-release
		return "PROXY old.corp:8080", nil
	})
	pacTimeout, pacColdTimeout = 20*time.Millisecond, 20*time.Millisecond
	old := withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://old/p.pac"})
	proxyFor(t, old, "https://a.example.test/")
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) { return "DIRECT", nil })
	current := withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://new/p.pac"})
	proxyFor(t, current, "https://a.example.test/")
	close(release)
	time.Sleep(50 * time.Millisecond)
	if got := proxyFor(t, current, "https://a.example.test/"); got != "" {
		t.Fatalf("old setting's answer leaked into the new cache: %q", got)
	}
}

func TestPACWithoutEngineAndExplicitProxyWins(t *testing.T) {
	withPACEvaluator(t, nil)
	if got := proxyFor(t, withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://wpad.corp/p.pac"}), "https://a.example.test/"); got != "" {
		t.Fatalf("no engine should go direct, got %q", got)
	}
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		t.Error("PAC evaluated despite an explicit proxy")
		return "", nil
	})
	if got := proxyFor(t, withGeneration(ProxySnapshot{HTTPSProxy: "http://explicit.corp:1", AutoDetect: true}), "https://a.example.test/"); got != "http://explicit.corp:1" {
		t.Fatalf("explicit: %q", got)
	}
}

func TestPACURLFromNativeSettings(t *testing.T) {
	mac := parseScutilProxy("<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://wpad.corp/proxy.pac\n}\n")
	if !mac.PACOnly || mac.PACURL != "http://wpad.corp/proxy.pac" {
		t.Fatalf("mac %+v", mac)
	}
	if own := parseScutilProxy("<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac\n}\n"); own.PACURL != "" {
		t.Fatalf("own PAC %+v", own)
	}
	win := snapshotFromWinINET(false, "", "", "http://wpad.corp/proxy.pac")
	if !win.PACOnly || win.PACURL != "http://wpad.corp/proxy.pac" {
		t.Fatalf("win %+v", win)
	}
	if other := withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://other/p.pac"}); other.Generation == withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://wpad.corp/proxy.pac"}).Generation {
		t.Fatal("a changed PAC URL must change the generation")
	}
}

func TestProxyFuncFollowsSourcePriority(t *testing.T) {
	source := PriorityProxySource{Environment: EnvironmentProxySource{LookupEnv: func(name string) (string, bool) {
		if name == "HTTPS_PROXY" {
			return "http://env.corp:3128", true
		}
		return "", false
	}}}
	request, _ := http.NewRequest(http.MethodGet, "https://relay.example.test/derp", nil)
	got, err := ProxyFunc(source)(request)
	if err != nil || got == nil || got.String() != "http://env.corp:3128" {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestProxyFuncLoopbackIgnoresMalformedProxy(t *testing.T) {
	source := StaticProxySource{Value: ProxySnapshot{HTTPSProxy: "http://bad%zz"}}
	request, _ := http.NewRequest(http.MethodGet, "https://127.0.0.1:8443/", nil)
	if got, err := ProxyFunc(source)(request); got != nil || err != nil {
		t.Fatalf("loopback got %v %v", got, err)
	}
}

func TestUseForDefaultTransportKeepsLoopbackDirect(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://env.corp:3128")
	transport := http.DefaultTransport.(*http.Transport)
	previous := transport.Proxy
	t.Cleanup(func() { transport.Proxy = previous })
	UseForDefaultTransport()
	for target, want := range map[string]string{"https://api.example.test/": "http://env.corp:3128", "https://127.0.0.1:8443/": "", "https://localhost/": ""} {
		request, _ := http.NewRequest(http.MethodGet, target, nil)
		got, err := transport.Proxy(request)
		if err != nil || got == nil && want != "" || got != nil && got.String() != want {
			t.Errorf("%s: got %v %v, want %q", target, got, err, want)
		}
	}
}

// A cold first discovery (WPAD in a fresh process) gets the longer wait; once the OS has answered, the short one.
func TestPACFirstEvaluationWaitsLonger(t *testing.T) {
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		time.Sleep(150 * time.Millisecond)
		return "PROXY p.corp:8080", nil
	})
	pacTimeout, pacColdTimeout = 30*time.Millisecond, 2*time.Second
	snapshot := withGeneration(ProxySnapshot{AutoDetect: true})
	if got := proxyFor(t, snapshot, "https://api.example.test/"); got != "http://p.corp:8080" {
		t.Fatalf("cold first request went direct: %q", got)
	}
	if got := proxyFor(t, snapshot, "https://other.example.test/"); got != "" {
		t.Fatalf("warm slow evaluation should be bounded by pacTimeout, got %q", got)
	}
}

// A cold WPAD discovery that fails fast (12180 while DHCP/DNS settle) is retried within the cold window.
func TestColdWPADFailureIsRetried(t *testing.T) {
	var calls atomic.Int32
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		if calls.Add(1) <= 2 {
			return "", errors.New("ERROR_WINHTTP_AUTODETECTION_FAILED")
		}
		return "PROXY p.corp:8080", nil
	})
	pacTimeout, pacColdTimeout, pacRetryInterval = 30*time.Millisecond, 2*time.Second, 20*time.Millisecond
	if got := proxyFor(t, withGeneration(ProxySnapshot{AutoDetect: true}), "https://api.example.test/"); got != "http://p.corp:8080" || calls.Load() != 3 {
		t.Fatalf("got %q after %d calls", got, calls.Load())
	}
}

// A configured PAC URL that fails is not retried: only WPAD discovery has the cold race.
func TestPACURLFailureIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		calls.Add(1)
		return "", errors.New("download failed")
	})
	pacTimeout, pacColdTimeout, pacRetryInterval = 30*time.Millisecond, 500*time.Millisecond, 20*time.Millisecond
	if got := proxyFor(t, withGeneration(ProxySnapshot{PACOnly: true, PACURL: "http://wpad.corp/p.pac"}), "https://api.example.test/"); got != "" || calls.Load() != 1 {
		t.Fatalf("got %q after %d calls", got, calls.Load())
	}
}

// Without a WPAD host on the network a failed discovery is not retried, and an always-failing one stays bounded.
func TestColdWPADRetryNeedsResolvableHostAndIsBounded(t *testing.T) {
	var calls atomic.Int32
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		calls.Add(1)
		return "", errors.New("ERROR_WINHTTP_AUTODETECTION_FAILED")
	})
	wpadResolvable = func(context.Context) bool { return false }
	pacTimeout, pacColdTimeout, pacRetryInterval = 30*time.Millisecond, time.Second, 20*time.Millisecond
	started := time.Now()
	if got := proxyFor(t, withGeneration(ProxySnapshot{AutoDetect: true}), "https://a.example.test/"); got != "" || calls.Load() != 1 || time.Since(started) > 500*time.Millisecond {
		t.Fatalf("no-WPAD network: %q after %d calls in %v", got, calls.Load(), time.Since(started))
	}
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		calls.Add(1)
		return "", errors.New("ERROR_WINHTTP_AUTODETECTION_FAILED")
	})
	calls.Store(0)
	pacTimeout, pacColdTimeout, pacRetryInterval = 30*time.Millisecond, 300*time.Millisecond, 20*time.Millisecond
	started = time.Now()
	if got := proxyFor(t, withGeneration(ProxySnapshot{AutoDetect: true, NoProxy: "other"}), "https://a.example.test/"); got != "" || time.Since(started) > 2*time.Second {
		t.Fatalf("bounded: %q after %v", got, time.Since(started))
	}
	if n := calls.Load(); n < 2 || n > 20 {
		t.Fatalf("%d attempts, want a bounded retry", n)
	}
}

// The daemon's control-plane requests follow the machine's company proxy (a TLS-inspecting firewall drops them when
// sent direct); only the guard's own private-tunnel PAC is ignored, so it cannot cut hostd off from the control plane.
func TestControlPlaneFollowsCompanyProxyButNotOwnPAC(t *testing.T) {
	var calls atomic.Int32
	withPACEvaluator(t, func(context.Context, ProxySnapshot, *url.URL) (string, error) {
		calls.Add(1)
		return "PROXY p.corp:8080", nil
	})
	scutil := func(pac string) ProxySnapshot {
		return parseScutilProxy("<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : " + pac + "\n}\n")
	}
	const control = "https://api.example.test/v1/machines"
	for name, test := range map[string]struct {
		system ProxySnapshot
		want   string
	}{
		"company PAC":   {scutil("http://127.0.0.1:8899/proxy.pac"), "http://p.corp:8080"},
		"HTTPS proxy":   {ProxySnapshot{HTTPSProxy: "http://p.corp:3128"}, "http://p.corp:3128"},
		"guard own PAC": {scutil("http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"), ""},
	} {
		calls.Store(0)
		source := PriorityProxySource{Administrator: StaticProxySource{}, Environment: StaticProxySource{}, System: StaticProxySource{Value: test.system}}
		snapshot, err := source.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := proxyFor(t, snapshot, control); got != test.want {
			t.Fatalf("%s: proxy %q, want %q", name, got, test.want)
		}
		if name == "guard own PAC" && calls.Load() != 0 {
			t.Fatalf("own PAC was evaluated")
		}
	}
}
