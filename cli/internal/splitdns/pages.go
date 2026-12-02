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
// the pages run no script and load nothing from elsewhere.
const pageCSS = `:root{color-scheme:light dark;--bg:#fff;--fg:#1f1f1f;--muted:#6b6b6b;--card:#fff;--border:#ebebeb;--brand:#3b4fe0;--brand-soft:rgba(59,79,224,.08)}
@media (prefers-color-scheme:dark){:root{--bg:#141414;--fg:#f4f4f4;--muted:#a3a3a3;--card:#1c1c1c;--border:rgba(255,255,255,.08);--brand:#7d8cff;--brand-soft:rgba(125,140,255,.12)}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font-family:Inter,ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif;font-size:15px;line-height:1.5;-webkit-font-smoothing:antialiased}
main{max-width:720px;margin:0 auto;padding:48px 16px}
.mark{display:inline-flex;align-items:center;gap:8px;color:var(--muted);font-size:13px;font-weight:500;letter-spacing:.01em}
.dot{width:8px;height:8px;border-radius:50%;background:var(--brand)}
h1{margin:8px 0 4px;font-size:28px;font-weight:600;letter-spacing:-.02em;overflow-wrap:anywhere}
p{margin:0 0 24px;color:var(--muted)}
ul{list-style:none;margin:0;padding:0;border:1px solid var(--border);border-radius:12px;background:var(--card);overflow:hidden}
li+li{border-top:1px solid var(--border)}
li a{display:flex;align-items:center;justify-content:space-between;gap:16px;padding:14px 16px;color:inherit;text-decoration:none}
li a:hover,li a:focus-visible{background:var(--brand-soft);outline:none}
.name{font-weight:500;overflow-wrap:anywhere}
.sub{display:block;color:var(--muted);font-size:13px;font-weight:400}
.url{color:var(--brand);font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:13px;white-space:nowrap}
.empty{border:1px dashed var(--border);border-radius:12px;padding:32px 16px;text-align:center;color:var(--muted)}
.empty a,p a{color:var(--brand)}
@media (max-width:480px){main{padding:32px 16px}h1{font-size:24px}li a{flex-direction:column;align-items:flex-start;gap:4px}.url{white-space:normal;overflow-wrap:anywhere}}`

// pageCSP admits exactly pageCSS and nothing else.
var pageCSP = func() string {
	sum := sha256.Sum256([]byte(pageCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; img-src 'none'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
}()

var pageTemplates = template.Must(template.New("page").Funcs(template.FuncMap{"css": func() template.CSS { return template.CSS(pageCSS) }}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
<title>{{.Title}} · Paperboat</title><style>{{css}}</style></head>
<body><main><div class="mark"><span class="dot"></span>Paperboat local access</div>
<h1>{{.Title}}</h1>
{{if .Machine}}<p>Open ports on this machine, reachable only from your own devices.</p>
{{if .Ports}}<ul>{{range .Ports}}<li><a href="{{.URL}}"><span class="name">{{.Label}}{{if .Names}}<span class="sub">{{.Names}}</span>{{end}}</span><span class="url">{{.Host}}</span></a></li>{{end}}</ul>
{{else}}<div class="empty">No open ports on {{.Title}} yet. Start a server and it appears here.</div>{{end}}
{{else}}<p>Open your machines from this device by name. Only your own devices can reach these addresses.</p>
{{if .Machines}}<ul>{{range .Machines}}<li><a href="{{.URL}}"><span class="name">{{.Label}}<span class="sub">{{.Ports}}</span></span><span class="url">{{.Host}}</span></a></li>{{end}}</ul>
{{else}}<div class="empty">No machines are reachable from this device yet. {{if .ConsoleURL}}<a href="{{.ConsoleURL}}">Open the Paperboat console</a> to add one.{{else}}Add one from the Paperboat console.{{end}}</div>{{end}}
{{end}}</main></body></html>
`))

type pagePort struct {
	Label, Names, Host string
	URL                template.URL
	port               int
}

type pageMachine struct {
	Label, Ports, Host string
	URL                template.URL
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

// rootPageData lists the machines this gateway routes (machines maps <machine>.<domain> to its names).
func rootPageData(domain, consoleURL string, machines map[string][]string) pageData {
	data := pageData{Title: domain, ConsoleURL: safeConsoleURL(consoleURL)}
	for base, services := range machines {
		count := 0
		for _, host := range services {
			if label, _, _ := strings.Cut(host, "."); NumericBrowserLabel(label) {
				count++
			}
		}
		ports := strconv.Itoa(count) + " open ports"
		if count == 1 {
			ports = "1 open port"
		}
		data.Machines = append(data.Machines, pageMachine{Label: strings.TrimSuffix(base, "."+domain), Ports: ports, Host: base, URL: hostURL(base)})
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
