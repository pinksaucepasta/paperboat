package splitdns

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func pageTestProxy(t *testing.T, consoleURL string) *Proxy {
	t.Helper()
	address := netip.MustParseAddr("127.100.0.2")
	routes := map[string]BrowserRoute{
		"3000.laptop." + testBrowserDomain:     {Address: address, Port: 3000},
		"8080.laptop." + testBrowserDomain:     {Address: address, Port: 8080},
		"jellyfin.laptop." + testBrowserDomain: {Address: address, Port: 8080},
		"22.homelab." + testBrowserDomain:      {Address: netip.MustParseAddr("127.100.0.3"), Port: 22},
	}
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: routes, ConsoleURL: func(context.Context) string { return consoleURL },
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("no dial in page tests")
		}})
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func getPage(t *testing.T, proxy *Proxy, host string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	return recorder
}

var styleBody = regexp.MustCompile(`(?s)<style>(.*?)</style>`)

// assertPageSecurity checks the CSP admits exactly the page's one style block, and nothing runs or loads.
func assertPageSecurity(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	csp := recorder.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "script-src") {
		t.Fatalf("CSP must not allow inline or any script: %q", csp)
	}
	body := recorder.Body.String()
	styles := styleBody.FindAllStringSubmatch(body, -1)
	if len(styles) != 1 {
		t.Fatalf("want one style block, got %d", len(styles))
	}
	sum := sha256.Sum256([]byte(styles[0][1]))
	if !strings.Contains(csp, "style-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
		t.Fatalf("CSP %q does not admit the served style block", csp)
	}
	if !strings.Contains(csp, "font-src https://fonts.gstatic.com;") || strings.Count(csp, "https://") != 2 {
		t.Fatalf("CSP must allow only Google Fonts besides the page: %q", csp)
	}
	links := regexp.MustCompile(`https?://[^"\s)]+`).FindAllString(body, -1)
	for _, link := range links {
		if !strings.HasPrefix(link, "https://fonts.googleapis.com/css2?") && link != "https://fonts.gstatic.com" && !strings.HasSuffix(strings.SplitN(strings.TrimPrefix(link, "https://"), "/", 2)[0], testBrowserDomain) && !strings.HasPrefix(link, "https://console.example.test/") {
			t.Fatalf("page references %q", link)
		}
	}
	body = strings.NewReplacer("https://fonts.googleapis.com", "", "https://fonts.gstatic.com", "").Replace(body)
	lower := strings.ToLower(body)
	for _, banned := range []string{"<script", " on", "javascript:", "http://", "//fonts", "<img", "url(h", "url(/", "url('", `url("`} {
		if banned == " on" {
			if regexp.MustCompile(`<[^>]*\son[a-z]+=`).MatchString(lower) {
				t.Fatalf("page has an inline event handler: %s", body)
			}
			continue
		}
		if strings.Contains(lower, banned) {
			t.Fatalf("page contains %q: %s", banned, body)
		}
	}
	if recorder.Header().Get("X-Content-Type-Options") != "nosniff" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing page headers: %v", recorder.Header())
	}
	savePageFixture(t, body)
	return body
}

// savePageFixture writes the rendered page for screenshots when PB_PAGE_FIXTURE_DIR is set.
func savePageFixture(t *testing.T, body string) {
	if dir := os.Getenv("PB_PAGE_FIXTURE_DIR"); dir != "" {
		name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + ".html"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMachinePageListsPortsWithNamesAndStrictCSP(t *testing.T) {
	body := assertPageSecurity(t, getPage(t, pageTestProxy(t, ""), "laptop."+testBrowserDomain))
	for _, want := range []string{
		"<title>laptop · Paperboat</title>", "<h1>laptop</h1>",
		`href="https://3000.laptop.` + testBrowserDomain + `/"`, "Port 3000",
		`href="https://8080.laptop.` + testBrowserDomain + `/"`, "Port 8080", "jellyfin",
		`name="viewport"`, "prefers-color-scheme:dark",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("machine page lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "Port 3000") > strings.Index(body, "Port 8080") {
		t.Fatal("ports are not in order")
	}
	if strings.Contains(body, "homelab") {
		t.Fatal("machine page lists another machine")
	}
}

func TestRootPageListsKnownMachines(t *testing.T) {
	body := assertPageSecurity(t, getPage(t, pageTestProxy(t, "https://console.example.test/machines"), testBrowserDomain))
	for _, want := range []string{"<details>", "Local access", `href="https://3000.laptop.` + testBrowserDomain + `/"`, "jellyfin", `href="https://laptop.` + testBrowserDomain + `/"`, `href="https://homelab.` + testBrowserDomain + `/"`, "2 open ports", "1 open port"} {
		if !strings.Contains(body, want) {
			t.Fatalf("root page lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, ">homelab<") > strings.Index(body, ">laptop<") {
		t.Fatal("machines are not sorted")
	}
}

func TestRootPageRefusesOtherPathsAndMethods(t *testing.T) {
	proxy := pageTestProxy(t, "")
	request := httptest.NewRequest(http.MethodPost, "http://"+testBrowserDomain+"/", nil)
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status %d", recorder.Code)
	}
	request = httptest.NewRequest(http.MethodGet, "http://"+testBrowserDomain+"/x", nil)
	recorder = httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("other path status %d", recorder.Code)
	}
}

func renderPage(t *testing.T, data pageData, name string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	writePage(recorder, httptest.NewRequest(http.MethodGet, "http://"+testBrowserDomain+"/", nil), data)
	t.Run(name, func(t *testing.T) { assertPageSecurity(t, recorder) })
	return recorder.Body.String()
}

func TestPagesEmptyStates(t *testing.T) {
	machine := renderPage(t, machinePageData("laptop."+testBrowserDomain, testBrowserDomain, nil, nil), "machine")
	if !strings.Contains(machine, "No open ports on laptop yet. Start a server and it appears here.") {
		t.Fatalf("machine empty state missing:\n%s", machine)
	}
	root := renderPage(t, rootPageData(testBrowserDomain, "https://console.example.test/", nil, nil), "root")
	if !strings.Contains(root, `<a href="https://console.example.test/">Open the Paperboat console</a>`) {
		t.Fatalf("root empty state lacks the console link:\n%s", root)
	}
	plain := renderPage(t, rootPageData(testBrowserDomain, "", nil, nil), "root-no-console")
	if strings.Contains(plain, "<a ") || !strings.Contains(plain, "Add one from the Paperboat console.") {
		t.Fatalf("root empty state without console:\n%s", plain)
	}
}

func TestPagesEscapeHostileNames(t *testing.T) {
	hostile := `<script>alert(1)</script>"><img src=x onerror=alert(2)>`
	data := pageData{Title: hostile, Machine: true, Ports: []pagePort{{Label: hostile, Names: hostile, Host: hostile, URL: hostURL("3000.laptop." + testBrowserDomain)}}}
	machine := renderPage(t, data, "machine")
	root := renderPage(t, pageData{Title: hostile, Machines: []pageMachine{{Label: hostile, Count: hostile, Host: hostile, URL: hostURL("laptop." + testBrowserDomain), Ports: []pagePort{{Label: hostile, Names: hostile, Host: hostile, URL: hostURL("3000.laptop." + testBrowserDomain)}}}}}, "root")
	for _, body := range []string{machine, root} {
		if strings.Contains(body, "<script>") || strings.Contains(body, "<img") || !strings.Contains(body, "&lt;script&gt;") {
			t.Fatalf("hostile name not escaped:\n%s", body)
		}
	}
	empty := renderPage(t, pageData{Title: hostile, Machine: true}, "empty")
	if strings.Contains(empty, "<script>") {
		t.Fatalf("empty state not escaped:\n%s", empty)
	}
	for _, bad := range []string{"javascript:alert(1)", "http://console.example.test/", "https://user:pw@console.example.test/", `https://x" onmouseover="a`} {
		if got := safeConsoleURL(bad); got != "" && strings.ContainsAny(got, `"<>`) || strings.HasPrefix(got, "javascript") || strings.HasPrefix(got, "http:") || strings.Contains(got, "@") {
			t.Fatalf("safeConsoleURL(%q) = %q", bad, got)
		}
	}
	if bytes.Contains([]byte(renderPage(t, rootPageData(testBrowserDomain, "javascript:alert(1)", nil, nil), "js-console")), []byte("javascript")) {
		t.Fatal("javascript console URL rendered")
	}
}

// TestRenderPageFixtures writes sample pages under a real zone for screenshots:
// PB_PAGE_FIXTURE_DIR=dir PB_PAGE_FIXTURE_DOMAIN=<zone> go test -run TestRenderPageFixtures.
func TestRenderPageFixtures(t *testing.T) {
	dir, domain := os.Getenv("PB_PAGE_FIXTURE_DIR"), os.Getenv("PB_PAGE_FIXTURE_DOMAIN")
	if dir == "" || domain == "" {
		t.Skip("set PB_PAGE_FIXTURE_DIR and PB_PAGE_FIXTURE_DOMAIN to render screenshot fixtures")
	}
	laptop, homelab := netip.MustParseAddr("127.100.0.2"), netip.MustParseAddr("127.100.0.3")
	routes := map[string]BrowserRoute{
		"3000.laptop." + domain: {Address: laptop, Port: 3000}, "5173.laptop." + domain: {Address: laptop, Port: 5173},
		"8080.laptop." + domain: {Address: laptop, Port: 8080}, "api.laptop." + domain: {Address: laptop, Port: 8080},
		"web.laptop." + domain: {Address: laptop, Port: 3000}, "8096.homelab." + domain: {Address: homelab, Port: 8096},
		"jellyfin.homelab." + domain: {Address: homelab, Port: 8096}, "443.homelab." + domain: {Address: homelab, Port: 443, HTTPS: true},
	}
	proxy, err := NewProxy(ProxyConfig{Domain: domain, Routes: routes, DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("none") }})
	if err != nil {
		t.Fatal(err)
	}
	for name, host := range map[string]string{"machine.html": "laptop." + domain, "root.html": domain} {
		recorder := getPage(t, proxy, host)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: %d", name, recorder.Code)
		}
		if err := os.WriteFile(filepath.Join(dir, name), recorder.Body.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]pageData{"machine-empty.html": machinePageData("laptop."+domain, domain, nil, nil), "root-empty.html": rootPageData(domain, "https://console.example.test/", nil, nil)} {
		recorder := httptest.NewRecorder()
		writePage(recorder, httptest.NewRequest(http.MethodGet, "http://"+domain+"/", nil), data)
		if err := os.WriteFile(filepath.Join(dir, name), recorder.Body.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProxyAdmitsTheBareDomainForTLS(t *testing.T) {
	proxy := pageTestProxy(t, "")
	if _, page := proxy.routedName(testBrowserDomain); !page {
		t.Fatal("the bare domain is not admitted for a certificate")
	}
	if permitted, page := proxy.routedName("x" + testBrowserDomain); permitted || page {
		t.Fatal("a look-alike of the bare domain was admitted")
	}
}
