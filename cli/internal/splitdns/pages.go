package splitdns

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// pageCSS is the only inline style of the local access pages, admitted by its CSP hash. Colours and radii
// are the console's tokens (console/app/globals.css); the lockup follows brand/src/components/Lockup.astro.
// Brand fonts come from Google Fonts when online (pageFontsURL) and fall back to system fonts offline.
const pageCSS = `:root{color-scheme:light dark;--radius:.625rem;--brand:oklch(.513 .236 264.4);--brand-from:oklch(.601 .204 264.9);--link:var(--brand);--cobalt:#1d52eb;--ink:#141414;--background:oklch(1 0 0);--foreground:oklch(.16 0 0);--card:oklch(1 0 0);--muted-foreground:oklch(.53 0 0);--accent:oklch(.955 0 0);--border:oklch(.928 0 0);--surface:oklch(.977 0 0);--font-sans:Geist,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;--font-heading:Figtree,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;--font-mono:"JetBrains Mono",ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
@media (prefers-color-scheme:dark){:root{--link:var(--brand-from);--ink:oklch(.97 0 0);--background:oklch(.18 0 0);--foreground:oklch(.97 0 0);--card:oklch(.215 0 0);--muted-foreground:oklch(.69 0 0);--accent:oklch(.26 0 0);--border:oklch(1 0 0/8%);--surface:oklch(.215 0 0)}}
*{box-sizing:border-box}
body{margin:0;background:var(--background);color:var(--foreground);font-family:var(--font-sans);font-size:14px;font-weight:400;line-height:1.43;-webkit-font-smoothing:antialiased}
header{height:3rem;border-bottom:1px solid var(--border);background:var(--card)}
.bar{max-width:56rem;height:100%;margin:0 auto;padding:0 16px;display:flex;align-items:center;justify-content:space-between;gap:12px}
.lockup{display:inline-flex;align-items:center;gap:12px}
.lockup svg{color:var(--cobalt);flex:none}
.lockup-name{font-family:var(--font-heading);font-size:18px;font-weight:600;line-height:1;letter-spacing:-.025em;color:var(--ink)}
.tag{font-size:12px;font-weight:500;color:var(--muted-foreground)}
main{max-width:56rem;margin:0 auto;padding:24px 16px 48px}
h1{margin:0;font-family:var(--font-heading);font-size:24px;line-height:2rem;font-weight:600;letter-spacing:-.025em;overflow-wrap:anywhere}
p{margin:4px 0 20px;color:var(--muted-foreground)}
ul{list-style:none;margin:0;padding:0}
.card{border:1px solid var(--border);border-radius:calc(var(--radius)*1.4);background:var(--card);overflow:hidden}
.card>li+li{border-top:1px solid var(--border)}
.row{display:flex;align-items:center;justify-content:space-between;gap:16px;min-height:48px;padding:10px 16px;color:inherit;text-decoration:none}
a.row:hover,a.row:focus-visible,summary:hover,summary:focus-visible{background:var(--accent);outline:none}
.name{font-weight:500;overflow-wrap:anywhere}
.sub{display:block;color:var(--muted-foreground);font-size:12px;font-weight:400}
.url{color:var(--link);font-family:var(--font-mono);font-size:13px;font-weight:400;white-space:nowrap}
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
@media (max-width:520px){.row{flex-direction:column;align-items:flex-start;gap:2px}summary.row{flex-direction:row}.url{white-space:normal;overflow-wrap:anywhere}.services .row,.services .none{padding-left:16px}}`

// pageFontsURL loads only the brand weights the pages use: Geist 400/500, Figtree 600, JetBrains Mono 400.
const pageFontsURL = "https://fonts.googleapis.com/css2?family=Figtree:wght@600&family=Geist:wght@400;500&family=JetBrains+Mono:wght@400&display=swap"

// pageCSP admits exactly pageCSS, the Google Fonts stylesheet and its font files, and nothing else.
var pageCSP = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src 'none'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
}()

// pageMark is the brand mark (brand/src/components/Mark.astro, path from brand/src/brand.ts) at the lockup's 18 px.
const pageMark = `<svg viewBox="0 0 600 360" height="18" width="30" fill="currentColor" aria-hidden="true"><path fill-rule="evenodd" d="M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"></path></svg>`

var pageTemplates = template.Must(template.New("page").Funcs(template.FuncMap{
	"css":   func() template.CSS { return template.CSS(pageCSS) },
	"mark":  func() template.HTML { return template.HTML(pageMark) },
	"fonts": func() template.URL { return template.URL(pageFontsURL) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin><link rel="stylesheet" href="{{fonts}}">
<title>{{.Title}} · Paperboat</title><style>{{css}}</style></head>
<body><header><div class="bar"><span class="lockup" aria-label="Paperboat">{{mark}}<span class="lockup-name">paperboat</span></span><span class="tag">Local access</span></div></header>
<main><h1>{{.Title}}</h1>
{{if .Machine}}<p>Open ports on this machine. Only your own devices can reach these addresses.</p>
{{if .Ports}}<ul class="card">{{range .Ports}}<li><a class="row" href="{{.URL}}"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span><span class="url">{{.Host}}</span></a></li>{{end}}</ul>
{{else}}<div class="empty">No open ports on {{.Title}} yet. Start a server and it appears here.</div>{{end}}
{{else}}<p>Your machines, reachable by name from this device. Open one to see its running services.</p>
{{if .Machines}}<ul class="card">{{range .Machines}}<li><details><summary class="row"><span class="lead"><svg class="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M6 3l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg><span class="name">{{.Label}}<span class="sub">{{.Count}}</span></span></span><span class="url">{{.Host}}</span></summary>
<ul class="services"><li><a class="row" href="{{.URL}}"><span class="name">All ports<span class="sub">Machine page</span></span><span class="url">{{.Host}}</span></a></li>{{range .Ports}}<li><a class="row" href="{{.URL}}"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span><span class="url">{{.Host}}</span></a></li>{{else}}<li class="none">No open ports yet.</li>{{end}}</ul></details></li>{{end}}</ul>
{{else}}<div class="empty">No machines are reachable from this device yet. {{if .ConsoleURL}}<a href="{{.ConsoleURL}}">Open the Paperboat console</a> to add one.{{else}}Add one from the Paperboat console.{{end}}</div>{{end}}
{{end}}</main></body></html>
`))

type pagePort struct {
	Label, Names, Host string
	URL                template.URL
	port               int
}

type pageMachine struct {
	Label, Count, Host string
	URL                template.URL
	Ports              []pagePort
}

type pageData struct {
	Title      string
	Machine    bool
	Ports      []pagePort
	Machines   []pageMachine
	ConsoleURL string
}

// hostURL is https://host/ for a hostname the route table already validated (DNS labels only).
func hostURL(host string) template.URL {
	return template.URL((&url.URL{Scheme: "https", Host: host, Path: "/"}).String())
}

// machinePageData lists the published ports of one machine (base = <machine>.<domain>). services are the
// routed names under base; a named service (<name>.<base>) that routes to the same port as a numeric
// one is shown as that port's name.
func machinePageData(base, domain string, services []string, routes map[string]BrowserRoute) pageData {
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
			ports[port] = &pagePort{Label: "Port " + label, Host: host, URL: hostURL(host), port: port}
			continue
		}
		names[route.Port] = append(names[route.Port], label)
	}
	data := pageData{Title: strings.TrimSuffix(base, "."+domain), Machine: true}
	for port, entry := range ports {
		if list := names[port]; len(list) > 0 {
			sort.Strings(list)
			entry.Names = strings.Join(list, ", ")
		}
		data.Ports = append(data.Ports, *entry)
	}
	sort.Slice(data.Ports, func(i, j int) bool { return data.Ports[i].port < data.Ports[j].port })
	return data
}

// rootPageData lists the machines this gateway routes (machines maps <machine>.<domain> to its names),
// each with its published ports.
func rootPageData(domain, consoleURL string, machines map[string][]string, routes map[string]BrowserRoute) pageData {
	data := pageData{Title: domain, ConsoleURL: safeConsoleURL(consoleURL)}
	for base, services := range machines {
		ports := machinePageData(base, domain, services, routes).Ports
		count := strconv.Itoa(len(ports)) + " open ports"
		if len(ports) == 1 {
			count = "1 open port"
		}
		data.Machines = append(data.Machines, pageMachine{Label: strings.TrimSuffix(base, "."+domain), Count: count, Host: base, URL: hostURL(base), Ports: ports})
	}
	sort.Slice(data.Machines, func(i, j int) bool { return data.Machines[i].Label < data.Machines[j].Label })
	return data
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
