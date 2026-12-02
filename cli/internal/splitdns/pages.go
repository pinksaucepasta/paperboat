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

// pageCSS is the only style of the local access pages. It is static, so the CSP admits it by hash:
// the pages run no script and load nothing from elsewhere. Colours and fonts follow brand/styles/brand.css.
const pageCSS = `:root{color-scheme:light dark;--bg:#fafafa;--fg:#171717;--muted:#6b6b6b;--card:#fff;--border:#e8e8e8;--brand:#1d52eb;--brand-soft:rgba(29,82,235,.07);--brand-font:"Figtree Variable",Figtree,"Geist Variable",Geist,ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
@media (prefers-color-scheme:dark){:root{--bg:#121212;--fg:#f4f4f4;--muted:#a3a3a3;--card:#1b1b1b;--border:rgba(255,255,255,.09);--brand:#6f97ff;--brand-soft:rgba(111,151,255,.1)}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font-family:"Geist Variable",Geist,Inter,ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif;font-size:15px;line-height:1.5;-webkit-font-smoothing:antialiased}
header{border-bottom:1px solid var(--border);background:var(--card)}
.bar{max-width:760px;margin:0 auto;padding:14px 16px;display:flex;align-items:center;justify-content:space-between;gap:12px}
.lockup{display:inline-flex;align-items:center;gap:10px;font-family:var(--brand-font);font-weight:600;font-size:19px;letter-spacing:-.025em;color:var(--fg)}
.lockup svg{width:28px;height:28px;flex:none}
.tag{font-size:12px;font-weight:500;color:var(--brand);background:var(--brand-soft);border-radius:999px;padding:3px 10px;white-space:nowrap}
main{max-width:760px;margin:0 auto;padding:40px 16px 56px}
h1{margin:0 0 4px;font-family:var(--brand-font);font-size:30px;font-weight:600;letter-spacing:-.025em;overflow-wrap:anywhere}
p{margin:0 0 24px;color:var(--muted)}
ul{list-style:none;margin:0;padding:0}
.card{border:1px solid var(--border);border-radius:14px;background:var(--card);overflow:hidden;box-shadow:0 1px 2px rgba(0,0,0,.04)}
.card>li+li{border-top:1px solid var(--border)}
.row{display:flex;align-items:center;justify-content:space-between;gap:16px;padding:14px 16px;color:inherit;text-decoration:none}
a.row:hover,a.row:focus-visible,summary:hover,summary:focus-visible{background:var(--brand-soft);outline:none}
.name{font-weight:500;overflow-wrap:anywhere}
.sub{display:block;color:var(--muted);font-size:13px;font-weight:400}
.url{color:var(--brand);font-family:"JetBrains Mono Variable",ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:13px;white-space:nowrap}
details>summary{list-style:none;cursor:pointer}
details>summary::-webkit-details-marker{display:none}
.chev{width:16px;height:16px;flex:none;color:var(--muted);transition:transform .15s}
details[open] .chev{transform:rotate(90deg)}
.lead{display:flex;align-items:center;gap:10px;min-width:0}
.services{border-top:1px solid var(--border);background:var(--bg);padding:4px 0}
.services .row{padding:10px 16px 10px 42px}
.services .none{padding:10px 16px 10px 42px;color:var(--muted);font-size:13px}
.empty{border:1px dashed var(--border);border-radius:14px;padding:32px 16px;text-align:center;color:var(--muted);background:var(--card)}
.empty a,p a{color:var(--brand)}
footer{max-width:760px;margin:0 auto;padding:0 16px 40px;color:var(--muted);font-size:13px}
@media (max-width:520px){main{padding:28px 16px 40px}h1{font-size:25px}.row{flex-direction:column;align-items:flex-start;gap:4px}summary.row{flex-direction:row}.url{white-space:normal;overflow-wrap:anywhere}.services .row,.services .none{padding-left:16px}}`

// pageCSP admits exactly pageCSS and nothing else.
var pageCSP = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; img-src 'none'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
}()

// pageMark is the Paperboat app icon (brand/public/favicon.svg).
const pageMark = `<svg viewBox="0 0 64 64" aria-hidden="true"><defs><linearGradient id="pbbg" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#4275f8"/><stop offset=".55" stop-color="#1d52eb"/><stop offset="1" stop-color="#0f3dd8"/></linearGradient><linearGradient id="pbboat" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffffff"/><stop offset="1" stop-color="#eaf0ff"/></linearGradient></defs><rect width="64" height="64" rx="15" fill="url(#pbbg)"/><path transform="translate(9.5 18.5) scale(0.075)" fill="url(#pbboat)" fill-rule="evenodd" d="M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"/></svg>`

var pageTemplates = template.Must(template.New("page").Funcs(template.FuncMap{
	"css":  func() template.CSS { return template.CSS(pageCSS) },
	"mark": func() template.HTML { return template.HTML(pageMark) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
<title>{{.Title}} · Paperboat</title><style>{{css}}</style></head>
<body><header><div class="bar"><span class="lockup">{{mark}}paperboat</span><span class="tag">Local access</span></div></header>
<main><h1>{{.Title}}</h1>
{{if .Machine}}<p>Open ports on this machine. Only your own devices can reach these addresses.</p>
{{if .Ports}}<ul class="card">{{range .Ports}}<li><a class="row" href="{{.URL}}"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span><span class="url">{{.Host}}</span></a></li>{{end}}</ul>
{{else}}<div class="empty">No open ports on {{.Title}} yet. Start a server and it appears here.</div>{{end}}
{{else}}<p>Your machines, reachable by name from this device. Open one to see its running services.</p>
{{if .Machines}}<ul class="card">{{range .Machines}}<li><details><summary class="row"><span class="lead"><svg class="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M6 3l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg><span class="name">{{.Label}}<span class="sub">{{.Count}}</span></span></span><span class="url">{{.Host}}</span></summary>
<ul class="services"><li><a class="row" href="{{.URL}}"><span class="name">All ports<span class="sub">Machine page</span></span><span class="url">{{.Host}}</span></a></li>{{range .Ports}}<li><a class="row" href="{{.URL}}"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span><span class="url">{{.Host}}</span></a></li>{{else}}<li class="none">No open ports yet.</li>{{end}}</ul></details></li>{{end}}</ul>
{{else}}<div class="empty">No machines are reachable from this device yet. {{if .ConsoleURL}}<a href="{{.ConsoleURL}}">Open the Paperboat console</a> to add one.{{else}}Add one from the Paperboat console.{{end}}</div>{{end}}
{{end}}</main><footer>Served by Paperboat on this device.</footer></body></html>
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
