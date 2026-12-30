/**
 * Everything the site says about addresses comes from the server's client configuration
 * (`GET /v1/client-configuration`), read when the site builds or the dev server starts; the only
 * setting is the API address, `PAPERBOAT_API_URL` (see .env.example). No domain is written in code.
 */
import { statusUrl as resolveStatusUrl } from "./status-url.mjs"
const apiUrl = import.meta.env.PAPERBOAT_API_URL
if (!apiUrl) throw new Error("PAPERBOAT_API_URL is required (see marketing/.env.example)")

const response = await fetch(new URL("/v1/client-configuration", apiUrl), { signal: AbortSignal.timeout(10_000) })
if (!response.ok) throw new Error(`Client configuration from ${apiUrl} failed with HTTP ${response.status}`)
const config = (await response.json()).data as {
  console_url: string
  installer_base_url: string
  local_access_base_domain: string
  ssh_endings: string[]
  tunnel_base_domain: string
  support_email?: string
}

export const apiBaseUrl = apiUrl
/** The one address people write to; undefined when the server publishes none. */
export const supportEmail = config.support_email
export const consoleUrl = config.console_url
/** The status page's address (PAPERBOAT_STATUS_URL, else status.<site domain> for an https site), when this deployment has one. */
export const statusUrl: string | undefined = resolveStatusUrl(
  import.meta.env.PAPERBOAT_SITE_URL,
  import.meta.env.PAPERBOAT_STATUS_URL,
)
/** Where the installers are served, e.g. https://get.example.test. */
export const installerBase = config.installer_base_url
/** The same address with /selfhost serves the installer of a Paperboat of your own. */
export const selfhostInstallUrl = `${installerBase}/selfhost`
export const localDomain = config.local_access_base_domain
/** The ending to show in a machine's SSH name: the first the server lists. Only for ssh; browser addresses use localDomain. */
export const sshDomain = config.ssh_endings[0]
export const tunnelDomain = config.tunnel_base_domain

/** The public source repository (PAPERBOAT_SOURCE_URL; LICENSE: MIT and AGPL-3.0): footer, nav, home page, security page, schemas. */
export const sourceUrl: string = import.meta.env.PAPERBOAT_SOURCE_URL
if (!sourceUrl) throw new Error("PAPERBOAT_SOURCE_URL is required (see marketing/.env.example)")
/** The documentation site (PAPERBOAT_DOCS_URL): the Docs links in the nav, the footer and the page buttons. */
export const docsUrl: string = import.meta.env.PAPERBOAT_DOCS_URL
if (!docsUrl) throw new Error("PAPERBOAT_DOCS_URL is required (see marketing/.env.example)")
/** The GitHub mark from Simple Icons (CC0), 24×24 viewBox. */
export const githubPath =
  "M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12"

/** Where Paperboat is on other sites, shown in the footer; a profile without an address shows its icon only. */
// Brand marks from Simple Icons (CC0), 24×24 viewBox.
export const socials: { label: string; path: string; href?: string }[] = [
  {
    label: "GitHub",
    href: sourceUrl,
    path: githubPath,
  },
  {
    label: "X",
    href: import.meta.env.PAPERBOAT_X_URL || undefined,
    path: "M14.234 10.162 22.977 0h-2.072l-7.591 8.824L7.251 0H.258l9.168 13.343L.258 24H2.33l8.016-9.318L16.749 24h6.993zm-2.837 3.299-.929-1.329L3.076 1.56h3.182l5.965 8.532.929 1.329 7.754 11.09h-3.182z",
  },
  {
    label: "Discord",
    href: import.meta.env.PAPERBOAT_DISCORD_URL || undefined,
    path: "M20.317 4.3698a19.7913 19.7913 0 00-4.8851-1.5152.0741.0741 0 00-.0785.0371c-.211.3753-.4447.8648-.6083 1.2495-1.8447-.2762-3.68-.2762-5.4868 0-.1636-.3933-.4058-.8742-.6177-1.2495a.077.077 0 00-.0785-.037 19.7363 19.7363 0 00-4.8852 1.515.0699.0699 0 00-.0321.0277C.5334 9.0458-.319 13.5799.0992 18.0578a.0824.0824 0 00.0312.0561c2.0528 1.5076 4.0413 2.4228 5.9929 3.0294a.0777.0777 0 00.0842-.0276c.4616-.6304.8731-1.2952 1.226-1.9942a.076.076 0 00-.0416-.1057c-.6528-.2476-1.2743-.5495-1.8722-.8923a.077.077 0 01-.0076-.1277c.1258-.0943.2517-.1923.3718-.2914a.0743.0743 0 01.0776-.0105c3.9278 1.7933 8.18 1.7933 12.0614 0a.0739.0739 0 01.0785.0095c.1202.099.246.1981.3728.2924a.077.077 0 01-.0066.1276 12.2986 12.2986 0 01-1.873.8914.0766.0766 0 00-.0407.1067c.3604.698.7719 1.3628 1.225 1.9932a.076.076 0 00.0842.0286c1.961-.6067 3.9495-1.5219 6.0023-3.0294a.077.077 0 00.0313-.0552c.5004-5.177-.8382-9.6739-3.5485-13.6604a.061.061 0 00-.0312-.0286zM8.02 15.3312c-1.1825 0-2.1569-1.0857-2.1569-2.419 0-1.3332.9555-2.4189 2.157-2.4189 1.2108 0 2.1757 1.0952 2.1568 2.419 0 1.3332-.9555 2.4189-2.1569 2.4189zm7.9748 0c-1.1825 0-2.1569-1.0857-2.1569-2.419 0-1.3332.9554-2.4189 2.1569-2.4189 1.2108 0 2.1757 1.0952 2.1568 2.419 0 1.3332-.946 2.4189-2.1568 2.4189Z",
  },
]

/**
 * The release GitHub marks Latest, read when the site builds, the way the installers find it. The install
 * address serves that release's installer assets, so "View install script" shows the same file at that tag.
 * Rebuild the site after a release to move the links.
 */
const latest = await fetch(`${sourceUrl}/releases/latest`, {
  method: "HEAD",
  redirect: "manual",
  signal: AbortSignal.timeout(10_000),
})
const releaseTag = latest.headers.get("location")?.match(/\/releases\/tag\/([^/?#]+)$/)?.[1]
if (!releaseTag) throw new Error(`${sourceUrl}/releases/latest names no release (HTTP ${latest.status})`)

/** The Android app: mobile.yml builds app-release.apk, and the release carries it under that name. Undefined while the Latest release has none. */
const apkUrl = `${sourceUrl}/releases/download/${releaseTag}/app-release.apk`
const apk = await fetch(apkUrl, { method: "HEAD", redirect: "manual", signal: AbortSignal.timeout(10_000) })
if (apk.status !== 302 && apk.status !== 404) throw new Error(`${apkUrl} failed with HTTP ${apk.status}`)
if (apk.status === 404)
  console.warn(`site: release ${releaseTag} has no app-release.apk; /apps/ shows no Android download`)
export const androidUrl: string | undefined = apk.status === 302 ? apkUrl : undefined

type InstallScript = "cli/tools/install.sh" | "cli/tools/install.ps1"
export const installScriptUrl = (path: InstallScript) => `${sourceUrl}/blob/${releaseTag}/${path}`

/** A file's JSON Schema on the server, the same as `pb <name> schema` prints: public, so an agent can read it. */
export const schemaUrl = (name: "policy" | "recipe" | "config-sync") => `${apiUrl}/v1/schemas/${name}`

/** Links that leave the site open in a new tab; the console stays in this one. */
export const linkTarget = (href: string) =>
  /^https?:/.test(href) && !href.startsWith(consoleUrl) ? { target: "_blank", rel: "noopener" } : {}

/** One address: it serves install.sh to curl and install.ps1 to PowerShell. */
export const installCommand = `curl -fsSL ${installerBase} | sh`
export const windowsInstallCommand = `irm ${installerBase} | iex`

/** Plans and prices (PLAN 1.3): the one place the site states them. */
export const plans = [
  {
    name: "Free",
    price: "$0",
    yearly: "$0",
    unit: "",
    bandwidth: "5 GB",
    machines: "100",
    publications: "10",
    browserTerminals: "10",
    detail: "For personal use: terminals, SSH, files, secrets and tunnels on your own machines.",
  },
  {
    name: "Pro",
    price: "$8",
    yearly: "$80",
    unit: "",
    bandwidth: "100 GB",
    machines: "1,000",
    publications: "100",
    browserTerminals: "100",
    detail: "Everything in Free, with more bandwidth. Add 100 GB any time.",
  },
  {
    name: "Team",
    price: "$15",
    yearly: "$150",
    unit: "a seat",
    bandwidth: "100 GB a seat",
    machines: "Unlimited",
    publications: "Unlimited",
    browserTerminals: "Unlimited",
    detail: "Members, and lasting access to each other's machines. Try it free for 14 days.",
  },
] as const

/**
 * Traffic through our servers is never cut off (user decision 2026-11-19): once the plan's
 * bandwidth is used it is slowed until the month resets. Relays also have a top speed.
 */
/** A plan's monthly bandwidth and the speed after it, for the pricing tables: "100 GB/seat/mo, then 1 Mbit/s". */
export const bandwidthCell = (i: number) =>
  `${plans[i].bandwidth.replace(" a seat", "/seat")}/mo, then ${speeds.after[i]}`

export const speeds = {
  /** Once the plan's bandwidth is used: Free, Pro, Team. */
  after: ["512 kbit/s", "1 Mbit/s", "1 Mbit/s"],
  /** Relayed traffic before that: Free, Pro, Team. */
  relay: ["10 Mbit/s", "100 Mbit/s", "100 Mbit/s"],
} as const

/** Extra bandwidth (PLAN 1.3): bought in 100 GB units for a paid workspace, used after the plan's own allowance. */
export const topUp = { size: "100 GB", price: "$5" }

/** How long each plan keeps its audit log (server config business.audit_retention_*). The privacy policy states it too. */
export const auditRetention = ["30 days", "90 days", "365 days"] as const
/** Network flow log retention per plan (who connected to which machine, when). Paid plans only (user decision 2026-12-09). */
export const flowLogRetention = ["–", "30 days", "90 days"] as const

/** SSO and SCIM are paid add-ons on a Team at any size, dollars a month (server config business.sso_addon_cents,
 * scim_addon_cents, sso_scim_addon_cents); a year costs addon_yearly_months months. */
export const addons = { sso: 100, scim: 100, both: 150, yearlyMonths: 10 }
export const addonPrices = `SSO $${addons.sso}/mo, SCIM $${addons.scim}/mo, both $${addons.both}/mo`

/** Tunnels with public TCP or UDP per plan, one count for both (server config billing.limits.raw_tunnels). */
export const rawTunnels = ["–", "10", "10 per seat"] as const

/** The mark: a paper boat on a 10 × 6 cell grid, 60 units per cell (brand guidelines 02). */
export const boatPath =
  "M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"
