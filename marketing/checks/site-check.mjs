// Checks the built site (dist/) without a browser: `bun run build && bun run check:site`.
// It fails on anything a visitor or a search engine would trip over: a missing or repeated title,
// a broken internal link or anchor, placeholder text, a page without a real command, a claim that
// does not match the server's configuration, a missing share image, invalid structured data.
import { readFileSync, readdirSync, existsSync, statSync } from "node:fs"
import { join } from "node:path"
import { spawnSync } from "node:child_process"
import { checkCommands } from "./commands.mjs"

const dist = new URL("../dist/", import.meta.url).pathname
const env = Object.fromEntries(
  readFileSync(new URL("../.env", import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line.includes("="))
    .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1).trim()]),
)
const config = (await (await fetch(new URL("/v1/client-configuration", env.PAPERBOAT_API_URL))).json()).data

const pages = new Map() // "/pricing/" -> html
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) walk(path)
    else if (name === "index.html")
      pages.set("/" + path.slice(dist.length).replace(/index\.html$/, ""), readFileSync(path, "utf8"))
    else if (name === "404.html") pages.set("/404.html", readFileSync(path, "utf8"))
  }
}
walk(dist)

const failures = []
const fail = (page, message) => failures.push(`${page}: ${message}`)
const text = (html) =>
  html
    .replace(/<(script|style)[\s\S]*?<\/\1>/g, " ")
    .replace(/<[^>]+>/g, " ")
    .replace(/&[a-z#0-9]+;/g, " ")
const first = (html, pattern) => html.match(pattern)?.[1]
const titles = new Map()
const descriptions = new Map()
const sitemap = readFileSync(join(dist, "sitemap.xml"), "utf8")

for (const [path, html] of pages) {
  const body = text(html)
  const noindex = /<meta name="robots" content="noindex"/.test(html)
  // A redirect (astro.config.mjs: /status/ to the status page) is not a page: it only must stay out of the sitemap.
  if (/<meta http-equiv="refresh"/.test(html)) {
    if (sitemap.includes(new URL(path, env.PAPERBOAT_SITE_URL).href + "<")) fail(path, "redirect is in sitemap.xml")
    continue
  }

  // One title, one description, one h1; unique across the site.
  const title = first(html, /<title>([^<]*)<\/title>/)
  const description = first(html, /<meta name="description" content="([^"]*)"/)
  if (!title || title.length < 20 || title.length > 80)
    fail(path, `title length ${title?.length ?? 0} (want 20-80): ${title}`)
  // Shared links show about 125 characters, on phones less; search results about 155.
  if (!description || description.length < 70 || description.length > 125)
    fail(path, `description length ${description?.length ?? 0} (want 70-125)`)
  if (titles.has(title)) fail(path, `same title as ${titles.get(title)}`)
  if (descriptions.has(description)) fail(path, `same description as ${descriptions.get(description)}`)
  titles.set(title, path)
  descriptions.set(description, path)
  if ((html.match(/<h1[\s>]/g) ?? []).length !== 1) fail(path, "needs exactly one h1")

  // Links that leave the site open in a new tab; the console opens in this one.
  for (const [tag, href] of html.matchAll(/<a\s[^>]*href="(https?:[^"]*)"[^>]*>/g))
    if (!href.startsWith(config.console_url) && !/target="_blank"/.test(tag))
      fail(path, `link to ${href} does not open in a new tab`)

  // Canonical, share image and sitemap agree with whether the page is indexable.
  const canonical = first(html, /<link rel="canonical" href="([^"]*)"/)
  if (!noindex && canonical !== new URL(path, env.PAPERBOAT_SITE_URL).href) fail(path, `canonical is ${canonical}`)
  if (!noindex && !sitemap.includes(`<loc>${canonical}</loc>`)) fail(path, "missing from sitemap.xml")
  if (noindex && sitemap.includes(new URL(path, env.PAPERBOAT_SITE_URL).href + "<"))
    fail(path, "noindex page is in sitemap.xml")
  const image = first(html, /<meta property="og:image" content="([^"]*)"/)
  if (!image || !existsSync(join(dist, new URL(image).pathname))) fail(path, `share image missing: ${image}`)

  // Structured data parses.
  for (const [, json] of html.matchAll(/<script type="application\/ld\+json">([\s\S]*?)<\/script>/g)) {
    try {
      JSON.parse(json)
    } catch {
      fail(path, "invalid JSON-LD")
    }
  }

  // Internal links and anchors resolve.
  for (const [, href] of html.matchAll(/<a [^>]*href="([^"]+)"/g)) {
    if (!href.startsWith("/") && !href.startsWith("#")) continue
    const [target, anchor] = href.split("#")
    const page = target === "" ? path : target.split("?")[0]
    const found = pages.get(page)
    // A link to a file the build serves as it is (the JSON Schemas under /schemas/) has no page.
    const file = !found && !page.endsWith("/") && existsSync(join(dist, page)) && statSync(join(dist, page)).isFile()
    if (!found && !file) fail(path, `broken link ${href}`)
    else if (anchor && found && !new RegExp(`id="${anchor}"`).test(found)) fail(path, `broken anchor ${href}`)
  }
  for (const [, tag] of html.matchAll(/(<img [^>]*>)/g))
    if (!/ alt="/.test(tag)) fail(path, `image without alt: ${tag.slice(0, 80)}`)

  // No word run into a link or a command ("aside.What our servers"): a space was lost in the markup.
  const marked = html.replace(/<(script|style)[\s\S]*?<\/\1>/g, "")
  for (const [hit] of marked.matchAll(
    /[A-Za-z,.;:]<(?:a|code|strong|kbd)\b(?![^>]*class="(?:fn|command)")[^>]*>[^<]{0,24}|<\/(?:a|code|strong|kbd)>[A-Za-z][^<]{0,24}/g,
  ))
    fail(path, `missing space around inline element: ${hit.replace(/<[^>]*>/g, "|")}`)

  // (Never call our own text honest or plain; "in seconds" and "in a minute" are time claims nobody measured.)
  // No placeholder or filler copy; no removed domains.
  for (const banned of [
    /being written/i,
    /keep going/i,
    /lorem ipsum/i,
    /\bseamless/i,
    /\bsupercharge/i,
    /\bunlock\b/i,
    /\brobust\b/i,
    /in today.s world/i,
    /\bhonest/i,
    /plain account/i,
    /\bin seconds\b/i,
    /\b(with)?in a minute\b/i,
    /\bhappily\b/i,
  ])
    if (banned.test(body)) fail(path, `banned text ${banned}`)
  // An em dash now and then is fine; a page full of them reads as machine-written.
  const dashes = (body.match(/—/g) ?? []).length
  if (dashes > 3) fail(path, `${dashes} em dashes (at most 3 per page)`)
  if (/\.local\.pprbt\.dev|tunnels\.pprbt\.dev/.test(html)) fail(path, "removed domain")
}

// Every feature and use-case page shows a real command.
for (const [path, html] of pages)
  if (/^\/(features|use-cases)\/[^/]+\/$/.test(path) && !/class="[^"]*\b(sheet|term)\b/.test(html))
    fail(path, "no command example")

// Claims that must match the server's configuration and the plan table (PLAN 1.3).
const home = pages.get("/")
const pricing = text(pages.get("/pricing/")).replace(/\s+/g, " ")
if (!home.includes(`data-copy="curl -fsSL ${config.installer_base_url} | sh"`))
  fail("/", "install command does not use the configured installer host")
if (!home.includes(`data-copy="irm ${config.installer_base_url} | iex"`))
  fail("/", "Windows install command does not use the configured installer host")
if (!home.includes(`href="${config.console_url}"`)) fail("/", "sign-in link is not the configured console")
if (!text(home).includes(`.${config.tunnel_base_domain}`))
  fail("/", "the example tunnel address is not on the configured domain")
if (!text(pages.get("/features/private-access/")).includes(`.${config.local_access_base_domain}`))
  fail("/features/private-access/", "example addresses are not on the configured local domain")
if (!text(pages.get("/features/ssh/")).includes(`studio.${config.ssh_endings[0]}`))
  fail("/features/ssh/", "example SSH names do not use the ending the server lists first")
for (const claim of [
  "$0",
  "$8",
  "$80 a year",
  "$15",
  "$150 a seat a year",
  "5 GB",
  "100 GB",
  "1,000",
  "Unlimited",
  "$5 per 100 GB",
  "90 days",
  "365 days",
])
  if (!pricing.includes(claim)) fail("/pricing/", `missing pricing claim ${claim}`)
if (!existsSync(join(dist, "robots.txt"))) fail("/robots.txt", "missing")

// Every pb and pbh command on the site runs as written (checks/commands.mjs). Inside the repository this
// needs a pb built from the same checkout: PB_BIN=/path/to/pb (cd cli && go build -o /path/to/pb ./cmd/pb).
const repo = new URL("../../", import.meta.url).pathname
if (existsSync(join(repo, "cli/cmd/pb"))) {
  if (!process.env.PB_BIN || !existsSync(process.env.PB_BIN))
    fail(
      "commands",
      "set PB_BIN to a pb built from this checkout (cd cli && go build -o /tmp/pb ./cmd/pb); the commands on the site are checked against it",
    )
  else
    console.log(
      `site-check: ${checkCommands(pages, fail, { pb: process.env.PB_BIN, repo })} commands checked against ${process.env.PB_BIN}`,
    )
}

// Numbers that have a source in the code are compared with it, when this build runs inside the repository.
//   Checked here: machine, tunnel, browser-terminal and TCP-and-UDP tunnel limits and shared-terminal viewers
//   and the traffic included (server/internal/limits/limits.go: the values the plans start with; an admin can change them, and
//   then this page is changed by hand); the prices of the plans (server/ee/billing/catalogue.go, the same); audit log
//   retention and the SSO and SCIM add-on prices (config/business.go); the top-up size (billing/workspace_topups.go);
//   the file-send limits (config.go).
//   NOT checked: the 7-day grace after a failed payment. It follows PLAN.md 1.3.
const source = (path) => (existsSync(join(repo, path)) ? readFileSync(join(repo, path), "utf8") : "")
const serverConfig = source("server/internal/config/config.go")
const limitsSource = source("server/internal/limits/limits.go")
if (serverConfig) {
  const business = source("server/internal/config/business.go")
  const number = (from, pattern) => Number(from.match(pattern)?.[1]?.replace(/_/g, ""))
  const shown = (n) => n.toLocaleString("en-US")
  const pageText = (page) => text(pages.get(page)).replace(/\s+/g, " ")
  const expect = (page, wanted, what) => {
    if (wanted.includes("NaN") || !pageText(page).includes(wanted))
      fail(page, `${what} differs from the server's (expected "${wanted}")`)
  }
  // What a plan starts with is one PlanSet line per plan in server/internal/limits.
  const limit = (name) =>
    ["Free", "Pro", "Team"].map((plan) =>
      number(limitsSource, new RegExp(`case ${plan}:\\n\\s*l\\.PlanSet = PlanSet\\{.*\\b${name}: ([\\d_]+)`)),
    )
  for (const [row, name] of [
    ["Machines", "Machines"],
    ["Tunnels running at once", "Publications"],
    ["Terminals open in the web console at once", "BrowserTerminals"],
  ]) {
    const [free, pro] = limit(name)
    expect("/pricing/", `${row} ${shown(free)} ${shown(pro)} Unlimited`, `${name} limits`)
  }
  // Free has none, so the page shows a dash there.
  const [freeRaw, proRaw, teamRaw] = limit("RawTunnels")
  expect(
    "/pricing/",
    `TCP and UDP tunnels ${freeRaw == 0 ? "– Not included" : freeRaw} ${proRaw} ${teamRaw} per seat`,
    "TCP and UDP tunnel limits",
  )
  for (const bytes of limit("TrafficBytes")) expect("/pricing/", `${bytes / 1e9} GB`, "traffic included")
  const catalogue = source("server/ee/billing/catalogue.go")
  for (const code of ["pro-month", "pro-year", "team-month", "team-year", "topup"])
    expect(
      "/pricing/",
      `$${number(catalogue, new RegExp(`Code: "${code}".* Cents: (\\d+)`)) / 100}`,
      `the price ${code}`,
    )
  expect(
    "/pricing/",
    `${number(limitsSource, /ViewersPerSharedTerminal: +(\d+)/)} possible viewers`,
    "shared terminal viewers",
  )
  const days = (plan) => number(business, new RegExp(`AuditRetention${plan}: +(\\d+) \\* day`))
  expect(
    "/pricing/",
    `Audit log kept for ${days("Free")} days ${days("Pro")} days ${days("Team")} days`,
    "audit log retention",
  )
  const flow = (plan) => business.match(new RegExp(`FlowRetention${plan}: +(\\d+)`))?.[1] ?? "NaN"
  expect(
    "/pricing/",
    `Network flow logs kept for ${flow("Free") === "0" ? "– Not included" : `${flow("Free")} days`} ${flow("Pro")} days ${flow("Team")} days`,
    "network flow log retention",
  )
  // SSO and SCIM are add-ons at any team size (no seat minimum); their monthly prices are in business.go.
  const dollars = (name) => number(business, new RegExp(`${name}: (\\d+)`)) / 100
  expect(
    "/pricing/",
    `SSO $${dollars("SSOAddonCents")}/mo, SCIM $${dollars("SCIMAddonCents")}/mo, both $${dollars("SSOSCIMAddonCents")}/mo`,
    "add-on prices",
  )
  expect("/pricing/", `costs ${number(business, /AddonYearlyMonths: (\d+)/)} months`, "add-on yearly price")
  expect(
    "/pricing/",
    `per ${number(source("server/ee/billing/workspace_topups.go"), /TopupUnitBytes int64 = ([\d_]+)/) / 1e9} GB`,
    "top-up size",
  )
  expect(
    "/features/files/",
    `Up to ${number(serverConfig, /AutomaticMaxBatchBytes: ([\d_]+)/) / 1e9} GB per send`,
    "file size limit",
  )
  expect(
    "/features/files/",
    `Up to ${shown(number(serverConfig, /MaxBatchFiles: ([\d_]+)/))} per send`,
    "files per send",
  )
}

// One type scale: every font size in the source is a token (the lockup follows the brand's mark-height rule).
const sources = (dir) =>
  readdirSync(dir, { withFileTypes: true }).flatMap((entry) =>
    entry.isDirectory() ? sources(join(dir, entry.name)) : [join(dir, entry.name)],
  )
for (const file of sources(new URL("../src/", import.meta.url).pathname).filter(
  (name) => /\.(astro|css)$/.test(name) && !name.endsWith("Lockup.astro"),
))
  for (const [declaration] of readFileSync(file, "utf8").matchAll(/font-size:[^;]+;/g))
    if (!/var\(--text-|inherit|0\.86em/.test(declaration) && !/--text-/.test(declaration))
      fail(file.split("/src/")[1], `font size outside the token set: ${declaration}`)

// With --external, every link to another site is fetched too (the sources of the comparison pages).
// A site that refuses automated requests (401, 403, 429) is listed but does not fail the check.
if (process.argv.includes("--external")) {
  const links = new Set()
  for (const html of pages.values())
    for (const [, href] of html.matchAll(/<a [^>]*href="(https:\/\/[^"]+)"/g)) links.add(href)
  const refused = []
  await Promise.all(
    [...links].map(async (href) => {
      try {
        const response = await fetch(href, {
          redirect: "follow",
          signal: AbortSignal.timeout(20_000),
          headers: { "User-Agent": "Mozilla/5.0 (link check)" },
        })
        if ([401, 403, 429].includes(response.status)) refused.push(`${response.status} ${href}`)
        else if (!response.ok) fail(href, `external link answers ${response.status}`)
      } catch (error) {
        // A few servers drop Node's connections but answer curl; ask once more that way before calling the link dead.
        const code = spawnSync("curl", [
          "-sS",
          "-L",
          "-o",
          "/dev/null",
          "-m",
          "25",
          "-w",
          "%{http_code}",
          href,
        ]).stdout?.toString()
        if (!/^[23]/.test(code ?? "")) fail(href, `external link failed: ${error.cause?.code ?? error.name}`)
      }
    }),
  )
  console.log(
    `site-check: ${links.size} external links, ${refused.length} refused automated requests${refused.length ? ":\n  " + refused.join("\n  ") : ""}`,
  )
}

if (failures.length) {
  console.error(failures.join("\n"))
  console.error(`\nsite-check: ${failures.length} problem(s) in ${pages.size} pages`)
  process.exit(1)
}
console.log(`site-check: ${pages.size} pages, 0 problems`)
