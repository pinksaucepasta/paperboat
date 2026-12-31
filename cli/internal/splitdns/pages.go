package splitdns

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/errorpage"
)

// pageCSS is the only inline style of the local access pages, admitted by its CSP hash. Colours and radii
// are the console's tokens (packages/ui/styles/globals.css); the lockup follows brand/src/components/Lockup.astro.
// Brand fonts come from Google Fonts when online (pageFontsURL) and fall back to system fonts offline.
const pageCSS = `:root{color-scheme:light dark;--radius:.625rem;--brand:oklch(.513 .236 264.4);--brand-from:oklch(.601 .204 264.9);--link:var(--brand);--mark:#1d52eb;--bad:oklch(.577 .245 27.3);--ink:#141414;--background:oklch(1 0 0);--foreground:oklch(.16 0 0);--card:oklch(1 0 0);--muted-foreground:oklch(.53 0 0);--accent:oklch(.955 0 0);--border:oklch(.928 0 0);--surface:oklch(.977 0 0);--font-sans:Geist,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;--font-heading:Figtree,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;--font-mono:"JetBrains Mono",ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
@media (prefers-color-scheme:dark){:root{--link:var(--brand-from);--bad:oklch(.704 .191 22.2);--ink:oklch(.97 0 0);--mark:var(--ink);--background:oklch(.18 0 0);--foreground:oklch(.97 0 0);--card:oklch(.215 0 0);--muted-foreground:oklch(.69 0 0);--accent:oklch(.26 0 0);--border:oklch(1 0 0/8%);--surface:oklch(.215 0 0)}}
*{box-sizing:border-box}
html{-webkit-text-size-adjust:100%;text-size-adjust:100%}
body{margin:0;background:var(--background);color:var(--foreground);font-family:var(--font-sans);font-size:14px;font-weight:400;line-height:1.43;-webkit-font-smoothing:antialiased}
header{height:3rem;border-bottom:1px solid var(--border);background:var(--card)}
.bar{max-width:56rem;height:100%;margin:0 auto;padding:0 16px;display:flex;align-items:center;justify-content:space-between;gap:12px}
.lockup{display:block;flex:none;overflow:visible}
.lockup-mark{fill:var(--mark)}
.lockup-name{fill:var(--ink)}
.tag{font-size:12px;font-weight:500;color:var(--muted-foreground)}
main{max-width:56rem;margin:0 auto;padding:24px 16px 48px}
h1{margin:0;font-family:var(--font-heading);font-size:24px;line-height:2rem;font-weight:600;letter-spacing:-.025em;overflow-wrap:anywhere}
p{margin:4px 0 20px;color:var(--muted-foreground)}
ul{list-style:none;margin:0;padding:0}
.card{border:1px solid var(--border);border-radius:calc(var(--radius)*1.4);background:var(--card);overflow:hidden}
.card>li+li{border-top:1px solid var(--border)}
.row{display:flex;align-items:center;justify-content:space-between;gap:16px;min-height:48px;padding:10px 16px;color:inherit;text-decoration:none}
a.row:hover,a.row:focus-visible,summary:hover,summary:focus-visible{background:var(--accent);outline:none}
.addrs{display:flex;flex-direction:column;align-items:flex-end;gap:2px;min-width:0}
.name{min-width:0;font-weight:500;overflow-wrap:anywhere}
.sub{display:block;color:var(--muted-foreground);font-size:12px;font-weight:400}
.url{min-width:0;text-decoration:none;overflow:hidden;text-overflow:ellipsis;color:var(--link);font-family:var(--font-mono);font-size:13px;font-weight:400;white-space:nowrap}
details>summary{list-style:none;cursor:pointer}
details>summary::-webkit-details-marker{display:none}
.chev{width:16px;height:16px;flex:none;color:var(--muted-foreground);transition:transform .15s}
details[open] .chev{transform:rotate(90deg)}
.lead{display:flex;align-items:center;gap:10px;min-width:0}
.services{border-top:1px solid var(--border);background:var(--surface)}
.services .row{padding-left:42px}
.services .none{padding:10px 16px 10px 42px;color:var(--muted-foreground)}
.empty{border:1px dashed var(--border);border-radius:calc(var(--radius)*1.4);padding:32px 16px;text-align:center;color:var(--muted-foreground)}
.empty a,p a{color:var(--link);font-weight:500}
.status{display:flex;align-items:center;justify-content:space-between;gap:16px;margin:12px 0 4px;padding:10px 16px;border:1px solid var(--border);border-radius:calc(var(--radius)*1.4);background:var(--card)}
.status.bad{border-color:var(--bad)}
.retry{flex:none;color:var(--link);font-weight:500;text-decoration:none}
.tabs{display:flex;gap:16px;margin:16px 0;border-bottom:1px solid var(--border)}
.tabs a{margin-bottom:-1px;padding:8px 0;border-bottom:2px solid transparent;color:var(--muted-foreground);font-weight:500;text-decoration:none}
.tabs a[aria-current]{border-bottom-color:var(--brand);color:var(--foreground)}
.tabs a:focus-visible{outline:2px solid var(--brand);outline-offset:2px}
.kind{margin-left:8px;color:var(--muted-foreground);font-weight:400}
.copy{color:inherit;user-select:all}
@media (max-width:640px){body{font-size:16px;line-height:1.5}main{padding:20px 16px 40px}h1{font-size:22px;line-height:1.75rem}.row{flex-direction:column;align-items:flex-start;gap:4px;min-height:56px;padding:12px 16px}summary.row{flex-direction:column}.lead{width:100%}.url{white-space:normal;overflow:visible;text-overflow:clip;overflow-wrap:anywhere;font-size:14px}summary .url{padding-left:26px}.sub{font-size:13px}.addrs{align-items:flex-start}.services .row,.services .none{padding-left:16px}.services .none{padding-top:12px;padding-bottom:12px}}`

// pageFontsURL loads only the brand weights the pages use: Geist 400/500, Figtree 600, JetBrains Mono 400.
const pageFontsURL = "https://fonts.googleapis.com/css2?family=Figtree:wght@600&family=Geist:wght@400;500&family=JetBrains+Mono:wght@400&display=swap"

// pageCSP admits exactly pageCSS, the Google Fonts stylesheet and its font files, the inline icon, and nothing else.
var pageCSP = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src data:; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
}()

// pageMark is the whole brand lockup as paths, so it never depends on a font: the mark (brand/src/brand.ts
// boatPath) at 18 px in cobalt (white in dark mode), a 12 px gap, and the "paperboat" wordmark outlined from Figtree 600 at 18 px
// with -0.025em tracking (brand/src/components/Lockup.astro).
const pageMark = `<svg class="lockup" viewBox="0 0 123.4 20" width="123.4" height="20" role="img" aria-label="Paperboat"><path class="lockup-mark" transform="scale(0.05)" fill-rule="evenodd" d="M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"/><path class="lockup-name" transform="translate(42 15.3) scale(0.018)" d="M67 200V-500H172L179 -408V200ZM337 12Q274 12 228.5 -20.5Q183 -53 159 -112Q135 -171 135 -250Q135 -330 159 -388.5Q183 -447 228.5 -479.5Q274 -512 337 -512Q405 -512 455.5 -479.5Q506 -447 534.5 -388.5Q563 -330 563 -250Q563 -171 534.5 -112Q506 -53 455.5 -20.5Q405 12 337 12ZM309 -90Q349 -90 380 -110.5Q411 -131 429.5 -167Q448 -203 448 -250Q448 -297 430.5 -333Q413 -369 382 -389Q351 -409 310 -409Q272 -409 242 -389Q212 -369 195.5 -333Q179 -297 179 -250Q179 -203 195.5 -167Q212 -131 241.5 -110.5Q271 -90 309 -90ZM939 0 934 -94V-257Q934 -308 923.5 -342.5Q913 -377 889.5 -395.5Q866 -414 827 -414Q791 -414 764 -399Q737 -384 718 -352L620 -388Q636 -421 662.5 -449.5Q689 -478 729.5 -495Q770 -512 827 -512Q900 -512 949 -483.5Q998 -455 1021.5 -402Q1045 -349 1045 -274L1042 0ZM795 12Q705 12 655.5 -28Q606 -68 606 -141Q606 -219 658.5 -260Q711 -301 805 -301H939V-215H841Q774 -215 747 -196.5Q720 -178 720 -144Q720 -115 743.5 -98.5Q767 -82 809 -82Q847 -82 875 -99Q903 -116 918.5 -144Q934 -172 934 -207H967Q967 -105 926 -46.5Q885 12 795 12ZM1138 200V-500H1243L1250 -408V200ZM1408 12Q1345 12 1299.5 -20.5Q1254 -53 1230 -112Q1206 -171 1206 -250Q1206 -330 1230 -388.5Q1254 -447 1299.5 -479.5Q1345 -512 1408 -512Q1476 -512 1526.5 -479.5Q1577 -447 1605.5 -388.5Q1634 -330 1634 -250Q1634 -171 1605.5 -112Q1577 -53 1526.5 -20.5Q1476 12 1408 12ZM1380 -90Q1420 -90 1451 -110.5Q1482 -131 1500.5 -167Q1519 -203 1519 -250Q1519 -297 1501.5 -333Q1484 -369 1453 -389Q1422 -409 1381 -409Q1343 -409 1313 -389Q1283 -369 1266.5 -333Q1250 -297 1250 -250Q1250 -203 1266.5 -167Q1283 -131 1312.5 -110.5Q1342 -90 1380 -90ZM1928 12Q1855 12 1798.5 -21.5Q1742 -55 1709.5 -114Q1677 -173 1677 -250Q1677 -327 1710 -386Q1743 -445 1800.5 -478.5Q1858 -512 1932 -512Q1999 -512 2053 -477.5Q2107 -443 2138.5 -378Q2170 -313 2170 -223H1777L1792 -237Q1792 -191 1812 -157.5Q1832 -124 1865 -106Q1898 -88 1938 -88Q1984 -88 2014 -108.5Q2044 -129 2061 -162L2160 -120Q2139 -80 2106.5 -50Q2074 -20 2029.5 -4Q1985 12 1928 12ZM1799 -295 1783 -309H2065L2050 -295Q2050 -336 2032 -362.5Q2014 -389 1986.5 -402.5Q1959 -416 1929 -416Q1899 -416 1869 -402.5Q1839 -389 1819 -362.5Q1799 -336 1799 -295ZM2305 -266Q2305 -347 2336 -399Q2367 -451 2416.5 -476.5Q2466 -502 2520 -502V-395Q2474 -395 2433.5 -382.5Q2393 -370 2368 -342Q2343 -314 2343 -268ZM2231 0V-500H2343V0ZM2569 0V-700H2681V-93L2675 0ZM2839 12Q2776 12 2730.5 -20.5Q2685 -53 2661 -112Q2637 -171 2637 -250Q2637 -330 2661 -388.5Q2685 -447 2730.5 -479.5Q2776 -512 2839 -512Q2907 -512 2957.5 -479.5Q3008 -447 3036.5 -388.5Q3065 -330 3065 -250Q3065 -171 3036.5 -112Q3008 -53 2957.5 -20.5Q2907 12 2839 12ZM2811 -90Q2851 -90 2882 -110.5Q2913 -131 2931.5 -167Q2950 -203 2950 -250Q2950 -297 2932.5 -333Q2915 -369 2884 -389Q2853 -409 2812 -409Q2774 -409 2744 -389Q2714 -369 2697.5 -333Q2681 -297 2681 -250Q2681 -203 2697.5 -167Q2714 -131 2743.5 -110.5Q2773 -90 2811 -90ZM3366 12Q3291 12 3232.5 -21.5Q3174 -55 3141 -114Q3108 -173 3108 -250Q3108 -327 3140.5 -386Q3173 -445 3231 -478.5Q3289 -512 3364 -512Q3439 -512 3497 -478.5Q3555 -445 3587.5 -386Q3620 -327 3620 -250Q3620 -173 3588 -114Q3556 -55 3498 -21.5Q3440 12 3366 12ZM3366 -91Q3407 -91 3439 -111.5Q3471 -132 3489 -167.5Q3507 -203 3507 -250Q3507 -297 3488.5 -332.5Q3470 -368 3438 -388.5Q3406 -409 3364 -409Q3322 -409 3290 -389Q3258 -369 3240 -333Q3222 -297 3222 -250Q3222 -203 3240.5 -167.5Q3259 -132 3291.5 -111.5Q3324 -91 3366 -91ZM3997 0 3992 -94V-257Q3992 -308 3981.5 -342.5Q3971 -377 3947.5 -395.5Q3924 -414 3885 -414Q3849 -414 3822 -399Q3795 -384 3776 -352L3678 -388Q3694 -421 3720.5 -449.5Q3747 -478 3787.5 -495Q3828 -512 3885 -512Q3958 -512 4007 -483.5Q4056 -455 4079.5 -402Q4103 -349 4103 -274L4100 0ZM3853 12Q3763 12 3713.5 -28Q3664 -68 3664 -141Q3664 -219 3716.5 -260Q3769 -301 3863 -301H3997V-215H3899Q3832 -215 3805 -196.5Q3778 -178 3778 -144Q3778 -115 3801.5 -98.5Q3825 -82 3867 -82Q3905 -82 3933 -99Q3961 -116 3976.5 -144Q3992 -172 3992 -207H4025Q4025 -105 3984 -46.5Q3943 12 3853 12ZM4390 12Q4311 12 4269.5 -27.5Q4228 -67 4228 -141V-656H4339V-162Q4339 -127 4355.5 -109Q4372 -91 4404 -91Q4414 -91 4426 -95Q4438 -99 4453 -110L4494 -25Q4468 -7 4442 2.5Q4416 12 4390 12ZM4145 -404V-500H4474V-404Z"/></svg>`

var pageTemplates = template.Must(template.New("page").Funcs(template.FuncMap{
	"css":   func() template.CSS { return template.CSS(pageCSS) },
	"mark":  func() template.HTML { return template.HTML(pageMark) },
	"fonts": func() template.URL { return template.URL(pageFontsURL) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
` + errorpage.Icon + `<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin><link rel="stylesheet" href="{{fonts}}">
<title>{{.Title}} · Paperboat</title><style>{{css}}</style></head>
<body><header><div class="bar">{{mark}}<span class="tag">Local access</span></div></header>
<main><h1>{{.Title}}</h1>
{{with .Reach}}<div class="status{{if not .OK}} bad{{end}}" role="status"><span class="name">{{if .OK}}{{.Text}}{{else}}Can't reach {{$.Title}} right now<span class="sub">{{.Text}}</span>{{end}}</span>{{if not .OK}}<a class="retry" href="?{{if $.Tab}}tab={{$.Tab}}&amp;{{end}}retry=1">Retry</a>{{end}}</div>{{end}}
{{if .Machine}}<nav class="tabs" aria-label="Views"><a href="?tab=services"{{if eq .Tab "services"}} aria-current="page"{{end}}>Published services</a><a href="?tab=ports"{{if eq .Tab "ports"}} aria-current="page"{{end}}>All ports</a></nav>
{{if eq .Tab "services"}}{{if .Services}}<ul class="card">{{range .Services}}<li class="row"><span class="name">{{.Name}}<span class="kind">{{.Kind}}</span></span>{{if .URL}}<a class="url" href="{{.URL}}" title="{{.Text}}">{{.Text}}</a>{{else if .Text}}<span class="url copy" title="{{.Text}}">{{.Text}}</span>{{end}}</li>{{end}}</ul>
{{else}}<div class="empty">No published services.</div>{{end}}
{{else}}{{if not .Device}}<p>Open ports on this machine. Only your own devices can reach these addresses.</p>
{{end}}{{if .Ports}}<ul class="card">{{if not .Device}}<li class="row"><span class="name">This machine<span class="sub">{{.Count}}</span></span>{{template "addrs" .Addrs}}</li>{{end}}{{range .Ports}}<li class="row"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span>{{template "addrs" .Addrs}}</li>{{end}}</ul>
{{else}}<div class="empty">{{if .Device}}No known ports on {{.Title}}.{{else}}No open ports on {{.Title}} yet. Start a server and it appears here.{{end}}</div>{{end}}{{end}}
{{else}}<p>Your machines, reachable by name from this device. Open one to see its running services.</p>
{{if .Machines}}<ul class="card">{{range .Machines}}<li><details><summary class="row"><span class="lead"><svg class="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M6 3l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg><span class="name">{{.Label}}<span class="sub">{{.Count}}</span></span></span>{{template "addrs" .Addrs}}</summary>
<ul class="services"><li><a class="row" href="{{.URL}}?tab=ports"><span class="name">All ports<span class="sub">Machine page</span></span><span class="url" title="{{.Host}}">{{.Host}}</span></a></li>{{range .Ports}}<li class="row"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span>{{template "addrs" .Addrs}}</li>{{else}}<li class="none">No open ports yet.</li>{{end}}</ul></details></li>{{end}}</ul>
{{else}}<div class="empty">No machines are reachable from here yet. {{if .ConsoleURL}}<a href="{{.ConsoleURL}}">Open the Paperboat console</a> to add one.{{else}}Add one from the Paperboat console.{{end}}</div>{{end}}
{{end}}</main></body></html>
{{define "addrs"}}<span class="addrs">{{range .}}<a class="url" href="{{.URL}}" title="{{.Text}}">{{.Text}}</a>{{end}}</span>{{end}}
`))

// pageAddr is one clickable address of a machine or port: its name or its IP address on this platform.
type pageAddr struct {
	Text string
	URL  template.URL
}

type pagePort struct {
	Label, Names, Host string
	Addrs              []pageAddr
	port               int
}

type pageMachine struct {
	Label, Count, Host string
	URL                template.URL
	Addrs              []pageAddr
	Ports              []pagePort
}

// pageReach is the status line of a machine page: Text says how it is reached, or why it is not (Retry then shows).
type pageReach struct {
	OK   bool
	Text string
}

type pageData struct {
	Title      string
	Machine    bool // a machine's or a device's page: the two tabs
	Device     bool
	Tab        string // "services" or "ports"
	Services   []pageService
	Count      string
	Addrs      []pageAddr // the machine's own addresses, on its page
	Reach      *pageReach // nil: the machine was not checked
	Ports      []pagePort
	Machines   []pageMachine
	ConsoleURL string
}

// nameAddr is the link to a routed name (DNS labels only, as the route table validated).
func nameAddr(scheme, host string) pageAddr {
	return pageAddr{host, template.URL((&url.URL{Scheme: scheme, Host: host, Path: "/"}).String())}
}

// pageAddrs are the addresses of a machine (port 0) or one of its ports: its name, and the IP address the route
// holds, which is the platform's own (100.127.x.y on a phone, 127.100.x.y on a laptop) and never taken from the
// request's Host, so a page lists the same links however it was opened.
func pageAddrs(host string, route BrowserRoute, port int, link pageLink) []pageAddr {
	addrs := []pageAddr{link(host)}
	if !route.Address.IsValid() {
		return addrs
	}
	text, scheme := route.Address.String(), "http"
	if port > 0 {
		text = net.JoinHostPort(text, strconv.Itoa(port))
	}
	if route.HTTPS {
		scheme = "https"
	}
	return append(addrs, pageAddr{text, template.URL((&url.URL{Scheme: scheme, Host: text, Path: "/"}).String())})
}

// machinePageData lists the published ports of one machine (base = <machine>.<domain>). services are the
// routed names under base; a named service (<name>.<base>) that routes to the same port as a numeric
// one is shown as that port's name.
func machinePageData(base, domain string, services []string, routes map[string]BrowserRoute, link pageLink) pageData {
	ports := map[int]*pagePort{}
	names := map[int][]string{}
	for _, host := range services {
		label, _, _ := strings.Cut(host, ".")
		route := routes[host]
		if NumericBrowserLabel(label) {
			port, err := strconv.Atoi(label)
			if err != nil {
				continue
			}
			ports[port] = &pagePort{Label: "Port " + label, Host: host, Addrs: pageAddrs(host, route, port, link), port: port}
			continue
		}
		names[route.Port] = append(names[route.Port], label)
	}
	data := pageData{Title: strings.TrimSuffix(base, "."+domain), Machine: true}
	if len(services) > 0 { // every route of a machine shares its address
		data.Addrs = pageAddrs(base, routes[services[0]], 0, link)
	}
	for port, entry := range ports {
		if list := names[port]; len(list) > 0 {
			sort.Strings(list)
			entry.Names = strings.Join(list, ", ")
		}
		data.Ports = append(data.Ports, *entry)
	}
	sort.Slice(data.Ports, func(i, j int) bool { return data.Ports[i].port < data.Ports[j].port })
	data.Count = portCount(len(data.Ports))
	return data
}

// show picks the tab: the asked one, else Published services when there are any, else All ports.
func (d *pageData) show(tab string) {
	if tab == "" {
		tab = "ports"
		if len(d.Services) > 0 {
			tab = "services"
		}
	}
	d.Tab = tab
}

// rootPageData lists the machines this gateway routes (machines maps <machine>.<domain> to its names),
// each with its published ports.
func rootPageData(domain, consoleURL string, machines map[string][]string, routes map[string]BrowserRoute, link pageLink) pageData {
	data := pageData{Title: domain, ConsoleURL: safeConsoleURL(consoleURL)}
	for base, services := range machines {
		machine := machinePageData(base, domain, services, routes, link)
		own := link(base)
		data.Machines = append(data.Machines, pageMachine{Label: machine.Title, Count: machine.Count, Host: own.Text, URL: own.URL, Addrs: machine.Addrs, Ports: machine.Ports})
	}
	sort.Slice(data.Machines, func(i, j int) bool { return data.Machines[i].Label < data.Machines[j].Label })
	return data
}

func portCount(n int) string {
	if n == 1 {
		return "1 open port"
	}
	return strconv.Itoa(n) + " open ports"
}

// safeConsoleURL keeps only an absolute https URL.
func safeConsoleURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	return parsed.String()
}

// writePage renders data with the local access headers; HEAD gets the headers only.
func writePage(w http.ResponseWriter, r *http.Request, data pageData) {
	var body bytes.Buffer
	if err := pageTemplates.Execute(&body, data); err != nil {
		http.Error(w, "Page unavailable", http.StatusInternalServerError)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", pageCSP)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body.Bytes())
}
