// Package errorpage is the one branded error page every Paperboat surface that answers a browser uses: the edge for
// its visitors and the local browser gateway (laptop daemon and phone) for the person at their own machine.
// Every browser-facing failure is this page: the status code is kept, the body says in plain words what
// happened and what to do, and a reference id ties the page to the log line for that failure. The look is the
// console's brand screen (packages/ui/components/brand-screen.tsx: brand-bar gradient, boat + wordmark top left, the
// Heading type scale), in light and dark mode alike, as the console's brand screen is. Prior art: cloudflared answers an unreachable
// origin with a fixed 502 (~/ref/cloudflared/proxy/proxy.go "Unable to reach the origin service"), keeping the code
// and naming the cause; Cloudflare's error pages show a Ray ID and the time for support the same way.
//
// The boat is console/app/icon.svg's path (packages/ui/components/logo.tsx); the wordmark is "paperboat" in Figtree 500,
// tracking -0.025em, converted to outlines so the page needs no font file. The page asks for no scripts or
// fonts and no outside images: Try again is a link to the same address.
package errorpage

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
	"time"
)

const boatPath = "M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"

const wordmarkPath = "M71.4 200V-500H160.1L164.7 -418.7Q191.9 -462.7 233.9 -487.4Q275.9 -512 329.8 -512Q397.2 -512 448.1 -479.2Q498.9 -446.4 527.3 -387.6Q555.8 -328.7 555.8 -250Q555.8 -172.3 527.3 -112.9Q498.9 -53.6 448.1 -20.8Q397.2 12 329.8 12Q276.2 12 234.6 -12.3Q193.1 -36.7 165.8 -79.8V200ZM307.4 -74.1Q351.6 -74.1 385.7 -96.6Q419.7 -119.1 439.4 -158.8Q459.1 -198.5 459.1 -250Q459.1 -301.5 439.9 -341.2Q420.8 -380.9 386.7 -403.2Q352.7 -425.6 308.4 -425.6Q266.9 -425.6 234.5 -403.2Q202.1 -380.9 184 -341.2Q165.8 -301.5 165.8 -250Q165.8 -198.5 183.9 -158.7Q202.1 -118.9 234 -96.5Q266 -74.1 307.4 -74.1ZM794.8 12Q705.8 12 656.3 -28.3Q606.8 -68.5 606.8 -141Q606.8 -217.9 658.2 -258.6Q709.7 -299.4 802 -299.4H935.6Q930.2 -363.1 902.4 -395.7Q874.7 -428.3 819.6 -428.3Q780.8 -428.3 752.5 -412.2Q724.1 -396.2 705.1 -362.5L621.4 -394.1Q639.1 -428.2 665.8 -454.8Q692.6 -481.4 730.6 -496.7Q768.6 -512 819.6 -512Q890.9 -512 938 -484Q985.1 -456.1 1008.3 -402.8Q1031.5 -349.5 1031 -272.3L1029.6 0H942.1L938.5 -64.3Q917.4 -27.7 881.1 -7.8Q844.8 12 794.8 12ZM803.2 -69.3Q843.6 -69.3 874 -86.6Q904.4 -104 921 -135.3Q937.6 -166.6 937.6 -208.3V-223.8H828.1Q759.5 -223.8 731.1 -202.6Q702.7 -181.4 702.7 -142.9Q702.7 -108.4 729.2 -88.8Q755.7 -69.3 803.2 -69.3ZM1131.4 200V-500H1220.1L1224.7 -418.7Q1251.9 -462.7 1293.9 -487.4Q1335.9 -512 1389.8 -512Q1457.2 -512 1508.1 -479.2Q1558.9 -446.4 1587.3 -387.6Q1615.8 -328.7 1615.8 -250Q1615.8 -172.3 1587.3 -112.9Q1558.9 -53.6 1508.1 -20.8Q1457.2 12 1389.8 12Q1336.2 12 1294.6 -12.3Q1253.1 -36.7 1225.8 -79.8V200ZM1367.4 -74.1Q1411.6 -74.1 1445.7 -96.6Q1479.7 -119.1 1499.4 -158.8Q1519.1 -198.5 1519.1 -250Q1519.1 -301.5 1499.9 -341.2Q1480.8 -380.9 1446.7 -403.2Q1412.7 -425.6 1368.4 -425.6Q1326.9 -425.6 1294.5 -403.2Q1262.1 -380.9 1244 -341.2Q1225.8 -301.5 1225.8 -250Q1225.8 -198.5 1243.9 -158.7Q1262.1 -118.9 1294 -96.5Q1326 -74.1 1367.4 -74.1ZM1916.2 12Q1843.2 12 1787 -21.5Q1730.8 -55 1698.8 -114Q1666.8 -173 1666.8 -250Q1666.8 -327 1699 -386Q1731.2 -445 1787.6 -478.5Q1844 -512 1916.9 -512Q1985.5 -512 2037.9 -477.5Q2090.3 -443 2119.8 -379.6Q2149.4 -316.3 2149.4 -229.6H1763.6Q1768.6 -156.1 1813.1 -114.6Q1857.6 -73.1 1922.9 -73.1Q1972.7 -73.1 2006.3 -96.3Q2039.9 -119.6 2058.6 -156.5L2141.1 -118.3Q2121.1 -78.9 2089.2 -49.5Q2057.3 -20 2013.9 -4Q1970.5 12 1916.2 12ZM1770.1 -305.2H2047.2Q2044.2 -345 2025.6 -372.7Q2007 -400.3 1978.3 -415Q1949.5 -429.8 1915 -429.8Q1881.5 -429.8 1849.4 -415.3Q1817.3 -400.8 1795.7 -372.9Q1774.1 -345 1770.1 -305.2ZM2218.4 0V-500H2312.8V-410.3Q2342.7 -457.3 2390.5 -479.6Q2438.4 -502 2489.8 -502V-412.3Q2444.9 -412.3 2404.4 -398.8Q2363.9 -385.3 2338.4 -354.4Q2312.8 -323.5 2312.8 -271.7V0ZM2800.8 12Q2746.9 12 2705.1 -12.6Q2663.2 -37.3 2635.9 -81.3L2632.1 0H2542.4V-700H2636.8V-420.2Q2664.1 -463.6 2705.6 -487.8Q2747.2 -512 2800.8 -512Q2868.2 -512 2919.1 -479.2Q2969.9 -446.4 2998.3 -387.6Q3026.8 -328.7 3026.8 -250Q3026.8 -172.3 2998.3 -112.9Q2969.9 -53.6 2919.1 -20.8Q2868.2 12 2800.8 12ZM2778.4 -74.1Q2822.6 -74.1 2856.7 -96.6Q2890.7 -119.1 2910.4 -158.8Q2930.1 -198.5 2930.1 -250Q2930.1 -301.5 2910.9 -341.2Q2891.8 -380.9 2857.7 -403.2Q2823.7 -425.6 2779.4 -425.6Q2737.9 -425.6 2705.5 -403.2Q2673.1 -380.9 2655 -341.2Q2636.8 -301.5 2636.8 -250Q2636.8 -198.5 2654.9 -158.7Q2673.1 -118.9 2705 -96.5Q2737 -74.1 2778.4 -74.1ZM3331.6 12Q3257.3 12 3200.1 -21.5Q3142.8 -55 3110.3 -114Q3077.8 -173 3077.8 -250Q3077.8 -327 3109.8 -386Q3141.8 -445 3199 -478.5Q3256.3 -512 3329.5 -512Q3403.8 -512 3461.1 -478.5Q3518.3 -445 3550.3 -386Q3582.3 -327 3582.3 -250Q3582.3 -173 3550.3 -114Q3518.4 -55 3461.6 -21.5Q3404.9 12 3331.6 12ZM3331.6 -74.8Q3377.3 -74.8 3412 -97.2Q3446.7 -119.7 3466.6 -159Q3486.5 -198.4 3486.5 -250Q3486.5 -301.6 3466.6 -341Q3446.6 -380.3 3411 -402.8Q3375.4 -425.2 3329.7 -425.2Q3283.9 -425.2 3248.7 -402.8Q3213.5 -380.3 3193.6 -341Q3173.7 -301.7 3173.7 -250.1Q3173.7 -198.5 3193.9 -159.1Q3214.2 -119.8 3249.9 -97.3Q3285.7 -74.8 3331.6 -74.8ZM3820.8 12Q3731.8 12 3682.3 -28.3Q3632.8 -68.5 3632.8 -141Q3632.8 -217.9 3684.2 -258.6Q3735.7 -299.4 3828 -299.4H3961.6Q3956.2 -363.1 3928.4 -395.7Q3900.7 -428.3 3845.6 -428.3Q3806.8 -428.3 3778.5 -412.2Q3750.1 -396.2 3731.1 -362.5L3647.4 -394.1Q3665.1 -428.2 3691.8 -454.8Q3718.6 -481.4 3756.6 -496.7Q3794.6 -512 3845.6 -512Q3916.9 -512 3964 -484Q4011.1 -456.1 4034.3 -402.8Q4057.5 -349.5 4057 -272.3L4055.6 0H3968.1L3964.5 -64.3Q3943.4 -27.7 3907.1 -7.8Q3870.8 12 3820.8 12ZM3829.2 -69.3Q3869.6 -69.3 3900 -86.6Q3930.4 -104 3947 -135.3Q3963.6 -166.6 3963.6 -208.3V-223.8H3854.1Q3785.5 -223.8 3757.1 -202.6Q3728.7 -181.4 3728.7 -142.9Q3728.7 -108.4 3755.2 -88.8Q3781.7 -69.3 3829.2 -69.3ZM4345.4 12Q4269.6 12 4228.8 -26.7Q4188.1 -65.3 4188.1 -136.6V-417.8H4103.1V-500H4188.1V-656H4282.5V-500H4425.5V-417.8H4282.5V-150.6Q4282.5 -114.1 4301.2 -94.6Q4319.9 -75.1 4354.6 -75.1Q4365.5 -75.1 4377.1 -79Q4388.8 -83 4406.5 -95.1L4441.8 -20.7Q4415.9 -3.6 4392.5 4.2Q4369 12 4345.4 12Z"

// Brand is the boat and the wordmark in white, for a page on the brand's blue: two inline SVGs.
const Brand = `<svg viewBox="0 0 600 360" aria-hidden="true"><defs><linearGradient id="boat" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff"/><stop offset="1" stop-color="#eaf0ff"/></linearGradient></defs><path fill="url(#boat)" fill-rule="evenodd" d="` + boatPath + `"/></svg>
<svg viewBox="0 -760 4445 1000" aria-hidden="true"><path d="` + wordmarkPath + `"/></svg>`

// Icon is the page's icon in the browser tab (console/app/icon.svg) as an inline picture; it needs img-src data:.
var Icon = `<link rel="icon" href="data:image/svg+xml;base64,` + base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><defs><linearGradient id="a" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#4275f8"/><stop offset=".55" stop-color="#1d52eb"/><stop offset="1" stop-color="#0f3dd8"/></linearGradient></defs><rect width="64" height="64" rx="15" fill="url(#a)"/><path transform="translate(9.5 18.5) scale(0.075)" fill="#fff" fill-rule="evenodd" d="`+boatPath+`"/></svg>`)) + `">`

// topography is the brand bar's pattern (packages/ui/styles/topography.svg) as one tile at twice its size, a small
// picture because the drawing itself is 90 KB and every error answer carries it.
//
//go:embed topography.png
var topography []byte

// Policy is the Content-Security-Policy of a page whose only active content is its own inline style and pictures.
const Policy = "default-src 'none'; img-src data:; style-src 'unsafe-inline'; frame-ancestors 'none'; form-action 'none'"

var pageTemplate = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light">
{{if .Refresh}}<meta http-equiv="refresh" content="{{.Refresh}}">{{end}}
` + Icon + `
<title>{{.Title}} - Paperboat</title>
<style>
*{box-sizing:border-box}
body{margin:0;isolation:isolate;min-height:100svh;background:linear-gradient(to bottom,#4275f8 0%,#1d52eb 55%,#0f3dd8 100%);color:#fff;font-family:Figtree,system-ui,-apple-system,"Segoe UI",sans-serif;-webkit-font-smoothing:antialiased}
body::before{content:"";position:fixed;inset:0;z-index:-1;pointer-events:none;background:url("data:image/png;base64,` + base64.StdEncoding.EncodeToString(topography) + `") 0 0/180px 180px;opacity:.1;-webkit-mask-image:linear-gradient(to bottom,transparent 25%,#000 85%);mask-image:linear-gradient(to bottom,transparent 25%,#000 85%)}
main{display:flex;min-height:100svh;flex-direction:column;align-items:center;justify-content:center;padding:96px 24px}
.brand{position:absolute;top:24px;left:24px;display:flex;align-items:center;gap:12px}
.brand svg{height:18px;display:block;fill:currentColor}
.content{display:flex;width:100%;max-width:36rem;flex-direction:column;gap:24px}
.text{display:flex;flex-direction:column;gap:12px}
h1{margin:0;font-size:clamp(1.75rem,4vw,2.5rem);line-height:1.1;font-weight:600;letter-spacing:-.03em;text-wrap:balance}
p{margin:0}
.message{font-size:1rem;line-height:1.5;color:rgba(255,255,255,.75)}
.action{align-self:flex-start;display:inline-flex;height:40px;align-items:center;padding:0 16px;border-radius:8px;background:#fff;color:#0f3dd8;font-size:.875rem;font-weight:500;text-decoration:none}
.action:hover{background:rgba(255,255,255,.9)}
.action:focus-visible{outline:2px solid rgba(255,255,255,.5);outline-offset:2px}
.meta{font-size:.8125rem;line-height:1.4;color:rgba(255,255,255,.65);overflow-wrap:anywhere}
.ref{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:.95em;user-select:all}
</style></head><body><main>
<div class="brand" role="img" aria-label="Paperboat">
` + Brand + `
</div>
<div class="content">
<div class="text"><h1>{{.Title}}</h1><p class="message">{{.Message}}</p></div>
{{if .ActionText}}<a class="action" href="{{.ActionURL}}">{{.ActionText}}</a>{{end}}
<p class="meta">Error {{.Status}} · Reference <code class="ref">{{.Reference}}</code>{{if .Node}} · Node <code class="ref">{{.Node}}</code>{{end}} · {{.Time}}</p>
</div>
</main></body></html>
`))

// ReferenceHeader carries the same id the page shows, so support finds the failure from either.
const ReferenceHeader = "X-Paperboat-Reference"

// Page is one error answer. ActionText and ActionURL make the page's action (an empty URL reloads the address);
// Refresh, when positive, reloads the page after that many seconds.
type Page struct {
	Status                                           int
	Title, Message, ActionText, ActionURL, Reference string
	Node                                             string // the answering node's visible name (its ID), shown beside the reference; empty hides it
	Refresh                                          int
}

// Write answers with the branded page and the status code.
func Write(w http.ResponseWriter, p Page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	h.Set(ReferenceHeader, p.Reference)
	// The page's only active content is its own inline style; this also replaces the stricter header some callers set.
	h.Set("Content-Security-Policy", Policy)
	w.WriteHeader(p.Status)
	_ = pageTemplate.Execute(w, struct {
		Page
		Time string
	}{p, time.Now().UTC().Format("2006-01-02 15:04:05 UTC")})
}
