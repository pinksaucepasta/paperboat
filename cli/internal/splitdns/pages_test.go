package splitdns

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func testURL(host string) template.URL { return nameAddr("https", host).URL }

func testLink(host string) pageAddr { return nameAddr("https", host) }

func pageTestProxy(t *testing.T, consoleURL string) *Proxy {
	t.Helper()
	return pageTestProxyAt(t, consoleURL, "127.100", "")
}

// pageTestProxyAt is the proxy of a platform whose machine addresses start with prefix (127.100 on a laptop,
// 100.127 on a phone) and whose pages are opened at httpAddr ("" is the laptop's 127.100.0.1:80).
func pageTestProxyAt(t *testing.T, consoleURL, prefix, httpAddr string) *Proxy {
	t.Helper()
	address := netip.MustParseAddr(prefix + ".1.2")
	routes := map[string]BrowserRoute{
		"3000.laptop." + testBrowserDomain:     {Address: address, Port: 3000},
		"8080.laptop." + testBrowserDomain:     {Address: address, Port: 8080},
		"jellyfin.laptop." + testBrowserDomain: {Address: address, Port: 8080},
		"22.homelab." + testBrowserDomain:      {Address: netip.MustParseAddr(prefix + ".1.3"), Port: 22},
	}
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: routes, HTTPListenAddr: httpAddr, ConsoleURL: func(context.Context) string { return consoleURL },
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
	if !strings.Contains(csp, "img-src data:;") || !strings.Contains(body, `<link rel="icon" href="data:image/svg+xml;base64,`) {
		t.Fatalf("no icon for the browser tab, or CSP %q does not admit it", csp)
	}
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
	// A machine's or port's IP address link (a certificate cannot name an IP) is the page's only plain-http reference.
	ipLink := regexp.MustCompile(`https?://\d+\.\d+\.\d+\.\d+(:\d+)?/`)
	links := regexp.MustCompile(`https?://[^"\s)]+`).FindAllString(ipLink.ReplaceAllString(body, ""), -1)
	for _, link := range links {
		if !strings.HasPrefix(link, "https://fonts.googleapis.com/css2?") && link != "https://fonts.gstatic.com" && !strings.HasSuffix(strings.SplitN(strings.TrimPrefix(link, "https://"), "/", 2)[0], testBrowserDomain) && !strings.HasPrefix(link, "https://console.example.test/") {
			t.Fatalf("page references %q", link)
		}
	}
	body = strings.NewReplacer("https://fonts.googleapis.com", "", "https://fonts.gstatic.com", "").Replace(body)
	lower := strings.ToLower(ipLink.ReplaceAllString(body, ""))
	for _, banned := range []string{"<script", " on", "javascript:", "http://", "//fonts", "<img", "url(h", "url(/", "url('", `url("`} {
		if banned == " on" {
			// Quoted attribute values are escaped text, not handlers: drop them before looking for ` onxxx=`.
			unquoted := regexp.MustCompile(`"[^"]*"`).ReplaceAllString(lower, `""`)
			if regexp.MustCompile(`<[^>]*\son[a-z]+=`).MatchString(unquoted) {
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
	machine := renderPage(t, machinePageData("laptop."+testBrowserDomain, testBrowserDomain, nil, nil, testLink), "machine")
	if !strings.Contains(machine, "No open ports on laptop yet. Start a server and it appears here.") {
		t.Fatalf("machine empty state missing:\n%s", machine)
	}
	root := renderPage(t, rootPageData(testBrowserDomain, "https://console.example.test/", nil, nil, testLink), "root")
	if !strings.Contains(root, `<a href="https://console.example.test/">Open the Paperboat console</a>`) {
		t.Fatalf("root empty state lacks the console link:\n%s", root)
	}
	plain := renderPage(t, rootPageData(testBrowserDomain, "", nil, nil, testLink), "root-no-console")
	if strings.Contains(plain, "<a ") || !strings.Contains(plain, "Add one from the Paperboat console.") {
		t.Fatalf("root empty state without console:\n%s", plain)
	}
}

func TestPagesEscapeHostileNames(t *testing.T) {
	hostile := `<script>alert(1)</script>"><img src=x onerror=alert(2)>`
	data := pageData{Title: hostile, Machine: true, Tab: "ports", Services: []pageService{{Name: hostile, Kind: hostile, Text: hostile}}, Ports: []pagePort{{Label: hostile, Names: hostile, Host: hostile, Addrs: []pageAddr{{hostile, testURL("3000.laptop." + testBrowserDomain)}}}}}
	machine := renderPage(t, data, "machine")
	root := renderPage(t, pageData{Title: hostile, Machines: []pageMachine{{Label: hostile, Count: hostile, Host: hostile, URL: testURL("laptop." + testBrowserDomain), Addrs: []pageAddr{{hostile, testURL("laptop." + testBrowserDomain)}}, Ports: []pagePort{{Label: hostile, Names: hostile, Host: hostile, Addrs: []pageAddr{{hostile, testURL("3000.laptop." + testBrowserDomain)}}}}}}}, "root")
	for _, body := range []string{machine, root} {
		if strings.Contains(body, "<script>") || strings.Contains(body, "<img") || !strings.Contains(body, "&lt;script&gt;") {
			t.Fatalf("hostile name not escaped:\n%s", body)
		}
	}
	services := renderPage(t, pageData{Title: hostile, Machine: true, Tab: "services", Services: data.Services}, "services")
	if strings.Contains(services, "<script>") || !strings.Contains(services, "&lt;script&gt;") {
		t.Fatalf("hostile service not escaped:\n%s", services)
	}
	empty := renderPage(t, pageData{Title: hostile, Machine: true, Tab: "ports"}, "empty")
	if strings.Contains(empty, "<script>") {
		t.Fatalf("empty state not escaped:\n%s", empty)
	}
	for _, bad := range []string{"javascript:alert(1)", "http://console.example.test/", "https://user:pw@console.example.test/", `https://x" onmouseover="a`} {
		if got := safeConsoleURL(bad); got != "" && strings.ContainsAny(got, `"<>`) || strings.HasPrefix(got, "javascript") || strings.HasPrefix(got, "http:") || strings.Contains(got, "@") {
			t.Fatalf("safeConsoleURL(%q) = %q", bad, got)
		}
	}
	if bytes.Contains([]byte(renderPage(t, rootPageData(testBrowserDomain, "javascript:alert(1)", nil, nil, testLink), "js-console")), []byte("javascript")) {
		t.Fatal("javascript console URL rendered")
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

// The pages are one shared template for laptops and phones: a phone gets its layout from the viewport, not from
// another page. These are the pieces that make it fit 360 dp without sideways scrolling.
func TestPagesFitPhoneWidths(t *testing.T) {
	long := "3000.a-very-long-machine-name-for-a-phone." + testBrowserDomain
	machine := renderPage(t, machinePageData("a-very-long-machine-name-for-a-phone."+testBrowserDomain, testBrowserDomain, []string{long}, nil, testLink), "machine")
	root := renderPage(t, rootPageData(testBrowserDomain, "", map[string][]string{"a-very-long-machine-name-for-a-phone." + testBrowserDomain: {long}}, nil, testLink), "root")
	for name, body := range map[string]string{"machine": machine, "root": root} {
		for _, want := range []string{
			`<meta name="viewport" content="width=device-width,initial-scale=1">`,
			"text-size-adjust:100%", "@media (max-width:640px)", "min-height:56px", "overflow-wrap:anywhere",
			`title="` + long + `"`, "prefers-color-scheme:dark",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s page lacks %q for phone widths", name, want)
			}
		}
	}
}

// Both addresses of every machine and port are links on the index and on each machine's page, on a laptop and on a
// phone, and the same whether the page was opened by IP address or by name (the links come from the routes, never
// from the request's Host).
func TestPagesShowBothAddressesHoweverOpened(t *testing.T) {
	for _, platform := range []struct{ name, prefix, gateway string }{
		{"laptop", "127.100", "127.100.0.1"},
		{"phone", "100.127", "100.127.0.1"},
	} {
		proxy := pageTestProxyAt(t, "", platform.prefix, platform.gateway+":80")
		laptop, homelab := platform.prefix+".1.2", platform.prefix+".1.3"
		machineLinks := []string{
			`href="https://laptop.` + testBrowserDomain + `/"`, `href="http://` + laptop + `/"`,
			`href="https://3000.laptop.` + testBrowserDomain + `/"`, `href="http://` + laptop + `:3000/"`,
			`href="https://8080.laptop.` + testBrowserDomain + `/"`, `href="http://` + laptop + `:8080/"`,
		}
		pages := map[string]struct {
			byName, byIP string
			want         []string
		}{
			"index": {testBrowserDomain, platform.gateway, append([]string{
				`href="https://homelab.` + testBrowserDomain + `/"`, `href="http://` + homelab + `/"`,
				`href="https://22.homelab.` + testBrowserDomain + `/"`, `href="http://` + homelab + `:22/"`,
			}, machineLinks...)},
			"machine": {"laptop." + testBrowserDomain, laptop, machineLinks},
		}
		for page, c := range pages {
			var bodies [2]string
			for i, host := range []string{c.byName, c.byIP} {
				t.Run(platform.name+"-"+page+"-opened-by-"+[]string{"name", "ip"}[i], func(t *testing.T) {
					bodies[i] = assertPageSecurity(t, getPage(t, proxy, host))
					for _, want := range c.want {
						if !strings.Contains(bodies[i], want) {
							t.Fatalf("%s page opened as %s lacks %q:\n%s", page, host, want, bodies[i])
						}
					}
				})
			}
			if bodies[0] != bodies[1] {
				t.Errorf("%s %s page differs between name and IP", platform.name, page)
			}
		}
	}
}

// A machine that announces port 80 answers there itself: its address is never the Paperboat machine page, on either
// platform (the listener or the VPN stack forwards port 80 to the machine; the proxy agrees when a Host names it).
func TestMachineAddressIsThePageOnlyWhenPort80IsNotAnnounced(t *testing.T) {
	for _, prefix := range []string{"127.100", "100.127"} {
		proxy := pageTestProxyAt(t, "", prefix, "")
		address := netip.MustParseAddr(prefix + ".1.2")
		if got := getPage(t, proxy, address.String()); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "Port 3000") {
			t.Fatalf("%s: no port 80 announced: status %d, want the machine page", prefix, got.Code)
		}
		routes := map[string]BrowserRoute{
			"80.laptop." + testBrowserDomain:   {Address: address, Port: 80},
			"3000.laptop." + testBrowserDomain: {Address: address, Port: 3000},
		}
		if err := proxy.SetRoutes(routes, nil); err != nil {
			t.Fatal(err)
		}
		if got := getPage(t, proxy, address.String()); got.Code == http.StatusOK || strings.Contains(got.Body.String(), "Port 3000") {
			t.Fatalf("%s: port 80 announced: status %d, the address showed the machine page", prefix, got.Code)
		}
	}
}

// A machine's name shows what is published there and, on a second tab, its ports; it opens on the services when the
// viewer has any. A device that lists neither 80 nor 443 shows its own page at its name instead of an error.
func TestMachinePageTabsAndDevicePage(t *testing.T) {
	domain := testBrowserDomain
	address := netip.MustParseAddr("127.100.1.2")
	device := func(id string, port int) BrowserRoute {
		return BrowserRoute{Address: ServiceDialKey(id), Port: port, MachineID: "mch_1", ServiceID: id}
	}
	listing := api.MachineServicesMachine{MachineID: "mch_1", Alias: "Laptop", ExitNode: true, BlockedServices: []api.BlockedService{{Name: "secretbox"}},
		PortNames: []api.PortName{{Name: "jellyfin", Port: 8080}, {Name: "dns", Port: 53}, {Name: "coolify", Port: 8080}}, TopLevelNames: []api.PortName{{Name: "coolify", Port: 8080}},
		LANServices: []api.LANService{
			{ID: "svc_test", Name: "test", Names: []string{"test.laptop"}, Kind: "host", Target: "192.168.1.20", Ports: "22,53/udp"},
			{ID: "svc_nas", Name: "nas", Names: []string{"nas", "nas.laptop"}, Kind: "host", Target: "192.168.1.22", Ports: "22"},
			{ID: "svc_photos", Name: "photos", Names: []string{"photos.nas", "photos.nas.laptop"}, Kind: "host_port", Target: "192.168.1.22", Port: 2283},
			{ID: "svc_web", Name: "web", Names: []string{"web.laptop"}, Kind: "host", Target: "192.168.1.21", Ports: "443"},
			{ID: "svc_net", Name: "office", Kind: "subnet", Target: "192.168.1.0/24"},
		}}
	dialed := 0
	proxy, err := NewProxy(ProxyConfig{Domain: domain,
		Routes: map[string]BrowserRoute{
			"8080.laptop." + domain: {Address: address, Port: 8080, MachineID: "mch_1"}, "jellyfin.laptop." + domain: {Address: address, Port: 8080, MachineID: "mch_1"},
			"coolify." + domain: {Address: address, Port: 8080, MachineID: "mch_1"}, "test.laptop." + domain: device("svc_test", 80), "web.laptop." + domain: device("svc_web", 443),
			"nas." + domain: device("svc_nas", 80), "nas.laptop." + domain: device("svc_nas", 80), "photos.nas." + domain: {Address: ServiceDialKey("svc_photos"), Port: 2283, MachineID: "mch_1", ServiceID: "svc_photos", OnePort: true},
		},
		Listing: func(alias, machineID string) (api.MachineServicesMachine, bool) {
			return listing, alias == "laptop" || machineID == "mch_1"
		},
		DialContext: func(_ context.Context, _, target string) (net.Conn, error) {
			dialed++
			if target != net.JoinHostPort(address.String(), "8080") {
				return nil, errors.New("nothing answers")
			}
			conn, other := net.Pipe()
			return conn, other.Close()
		}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(url string) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, url, nil))
		var body string
		t.Run(strings.NewReplacer("://", "-", "/", "-", "?", "-").Replace(url), func(t *testing.T) { body = assertPageSecurity(t, recorder) })
		return body
	}
	check := func(page, body string, has []string, lacks ...string) {
		t.Helper()
		for _, want := range has {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", page, want, body)
			}
		}
		for _, never := range lacks {
			if strings.Contains(body, never) {
				t.Errorf("%s has %q", page, never)
			}
		}
	}
	services := get("http://laptop." + domain + "/")
	check("the machine page", services, []string{`href="?tab=services" aria-current="page"`, `href="?tab=ports">All ports`,
		`href="https://jellyfin.laptop.` + domain + `/"`, "App, port 8080", `href="https://coolify.` + domain + `/"`,
		`title="dns.laptop.` + domain + `:53"`, `href="https://test.laptop.` + domain + `/"`, "Device, 192.168.1.20",
		"Network", "192.168.1.0/24", "Exit node", "pb exit use laptop",
		`href="https://nas.` + domain + `/"`, "App on 192.168.1.22", `href="https://photos.nas.` + domain + `/"`},
		"secretbox", "This machine", "coolify.laptop", "nas.laptop")
	// A device opened by its longer name shows its short one, and the app on it.
	for _, name := range []string{"nas", "nas.laptop"} {
		check("the device as "+name, get("http://"+name+"."+domain+"/?tab=services"), []string{"<h1>nas</h1>", `href="https://photos.nas.` + domain + `/"`}, "nas.laptop")
	}
	check("the ports tab", get("http://laptop."+domain+"/?tab=ports"), []string{`href="?tab=ports" aria-current="page"`, "This machine", "Port 8080"}, "Exit node")

	// Only the ports tab has something to show for the device: no App stands on it.
	check("the device page", get("http://test.laptop."+domain+"/"), []string{"<h1>test.laptop</h1>", `href="?tab=ports" aria-current="page"`,
		`href="https://22.test.laptop.` + domain + `/"`, "Port 22"}, "Port 53", "jellyfin", "This machine", "Open ports on this machine")
	check("the device's services", get("http://test.laptop."+domain+"/?tab=services"), []string{"No published services."}, "jellyfin", "Exit node")
	if dialed != 1 { // the machine page's one reachability check
		t.Errorf("pages dialed %d times", dialed)
	}
	// A port of a device is proxied, under its short name too.
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://22.nas."+domain+"/", nil))
	if recorder.Code != http.StatusBadGateway || dialed != 2 {
		t.Errorf("a port of a device: status %d after %d dials, want it proxied", recorder.Code, dialed)
	}
	// A device that lists 443 keeps opening its site.
	recorder = httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://web.laptop."+domain+"/", nil))
	if recorder.Code != http.StatusBadGateway || dialed != 3 {
		t.Errorf("a device with a website: status %d after %d dials, want it proxied", recorder.Code, dialed)
	}
	for _, query := range []string{"tab=other", "tab=ports&x=1", "x=1"} {
		refused := httptest.NewRecorder()
		proxy.ServeHTTP(refused, httptest.NewRequest(http.MethodGet, "http://laptop."+domain+"/?"+query, nil))
		if refused.Code != http.StatusNotFound {
			t.Errorf("?%s: status %d", query, refused.Code)
		}
	}
	// A machine with only a published Device still has a page.
	if err := proxy.SetRoutes(map[string]BrowserRoute{"test.laptop." + domain: device("svc_test", 80)}, nil); err != nil {
		t.Fatal(err)
	}
	check("a machine with a device only", get("http://laptop."+domain+"/?tab=services"), []string{"Device, 192.168.1.20"})
}
