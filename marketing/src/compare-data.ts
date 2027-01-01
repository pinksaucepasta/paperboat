/**
 * The compare pages: /compare (pick up to two products and see them beside Paperboat) and one
 * long page per product (pages/compare/[slug].astro). Every claim about another product links to
 * the page of its own documentation, pricing page or repository that says it; claims are rechecked
 * before each release of the site, and `checked` is the month of the last pass.
 * "No" means the product's documentation describes no such feature.
 */

/** When the claims about other products were last checked against their sources. */
export const checked = "December 2026"

export type RowId =
  | "terminal_persistent"
  | "terminal_replay"
  | "terminal_browser"
  | "terminal_share"
  | "terminal_record"
  | "terminal_paste"
  | "exec"
  | "ssh_keys"
  | "ssh_tools"
  | "ssh_vscode"
  | "files_send"
  | "files_inbox"
  | "files_large"
  | "env_secrets"
  | "env_where"
  | "config_sync"
  | "tunnel_quick"
  | "tunnel_inspect"
  | "tunnel_private"
  | "tunnel_permanent"
  | "tunnel_domains"
  | "tunnel_protocols"
  | "tunnel_dns"
  | "private_network"
  | "private_names"
  | "network_subnet"
  | "network_exit"
  | "no_client"
  | "containers"
  | "setup_one_line"
  | "encryption_native"
  | "encryption_public"
  | "teams"
  | "sso"
  | "audit_log"
  | "audit_stream"
  | "record_archive"
  | "machine_approval"
  | "access_rules"
  | "api_tokens"
  | "selfhost"
  | "outage"
  | "updates"
  | "automation"
  | "mcp"
  | "platforms"
  | "pricing_model"
  | "free_tier"

export type Section = { id: string; title: string; sentence: string; rows: { id: RowId; label: string }[] }

/** What every comparison answers, grouped the way Paperboat's features are. */
export const sections: Section[] = [
  {
    id: "terminals",
    title: "Terminals",
    sentence: "A shell on your machine that you can leave and come back to.",
    rows: [
      { id: "terminal_persistent", label: "Keeps running when you disconnect" },
      { id: "terminal_replay", label: "Shows the output you missed" },
      { id: "terminal_browser", label: "From a browser" },
      { id: "terminal_share", label: "Share a live session" },
      { id: "terminal_record", label: "Record and replay sessions" },
      { id: "terminal_paste", label: "Paste a screenshot into a terminal" },
    ],
  },
  {
    id: "exec",
    title: "Remote commands",
    sentence: "Run one command on another machine and get its output and exit code.",
    rows: [{ id: "exec", label: "Run a command on another machine" }],
  },
  {
    id: "ssh",
    title: "SSH",
    sentence: "Use ssh and the tools built on it, without managing keys or opening ports.",
    rows: [
      { id: "ssh_keys", label: "Keys handled for you" },
      { id: "ssh_tools", label: "ssh, scp, sftp and rsync" },
      { id: "ssh_vscode", label: "VS Code Remote-SSH" },
    ],
  },
  {
    id: "files",
    title: "Files",
    sentence: "Send a file to a machine without setting anything up.",
    rows: [
      { id: "files_send", label: "Send files to a machine" },
      { id: "files_inbox", label: "An inbox for received files" },
      { id: "files_large", label: "Large files and folders" },
    ],
  },
  {
    id: "env",
    title: "Environment variables",
    sentence: "The secrets your programs need, delivered to the machine that runs them.",
    rows: [
      { id: "env_secrets", label: "End-to-end encrypted variables" },
      { id: "env_where", label: "Where they are available" },
    ],
  },
  {
    id: "config",
    title: "Config sync",
    sentence: "The same settings on every machine, from a repository you control.",
    rows: [{ id: "config_sync", label: "Settings from a Git repository" }],
  },
  {
    id: "tunnels",
    title: "Tunnels",
    sentence: "A public address for something on your machine, for an hour or for good.",
    rows: [
      { id: "tunnel_quick", label: "Public link in one command" },
      { id: "tunnel_permanent", label: "Permanent addresses" },
      { id: "tunnel_private", label: "Links just for you or your team" },
      { id: "tunnel_inspect", label: "See and replay requests" },
      { id: "tunnel_domains", label: "Your own domains" },
      { id: "tunnel_protocols", label: "Protocols" },
      { id: "tunnel_dns", label: "Keep your DNS where it is" },
    ],
  },
  {
    id: "network",
    title: "Private network",
    sentence: "Your machines reach each other's ports without exposing them.",
    rows: [
      { id: "private_network", label: "Machines reach each other" },
      { id: "private_names", label: "A private HTTPS address for each port" },
      { id: "network_subnet", label: "Ports, LAN hosts and subnets through one machine" },
      { id: "network_exit", label: "Exit nodes" },
      { id: "no_client", label: "No VPN client or network adapter" },
      { id: "containers", label: "Runs in a container without extra privileges" },
    ],
  },
  {
    id: "setup",
    title: "New machines",
    sentence: "Bring a new machine in, set up and ready.",
    rows: [{ id: "setup_one_line", label: "Set up any number of machines in one command" }],
  },
  {
    id: "encryption",
    title: "Encryption",
    sentence: "Who could read your traffic on the way.",
    rows: [
      { id: "encryption_native", label: "Between your own machines" },
      { id: "encryption_public", label: "Public links" },
    ],
  },
  {
    id: "teams",
    title: "Teams and access",
    sentence: "Working with other people, and deciding who may do what.",
    rows: [
      { id: "teams", label: "Members and roles" },
      { id: "sso", label: "Single sign-on and directory sync" },
      { id: "audit_log", label: "Audit log" },
      { id: "audit_stream", label: "Export or send on the audit log" },
      { id: "record_archive", label: "Recordings in your own S3 bucket" },
      { id: "machine_approval", label: "Approve machines before they join" },
      { id: "access_rules", label: "Access rules, groups and tags" },
      { id: "api_tokens", label: "Tokens for automation" },
    ],
  },
  {
    id: "selfhost",
    title: "Self-hosting",
    sentence: "Which parts you can run on your own servers.",
    rows: [{ id: "selfhost", label: "Run it yourself" }],
  },
  {
    id: "reliability",
    title: "Reliability and automation",
    sentence: "What keeps working, and how scripts and agents use it.",
    rows: [
      { id: "outage", label: "Keeps working if the service is down" },
      { id: "updates", label: "Updates without closing terminals" },
      { id: "automation", label: "Output for scripts" },
      { id: "mcp", label: "MCP server for AI agents" },
    ],
  },
  {
    id: "platforms",
    title: "Platforms",
    sentence: "Where it runs.",
    rows: [{ id: "platforms", label: "Operating systems" }],
  },
  {
    id: "pricing",
    title: "Pricing",
    sentence: "How you pay, and what is free.",
    rows: [
      { id: "pricing_model", label: "How you pay" },
      { id: "free_tier", label: "Free plan" },
    ],
  },
]

/** A cell: a short, specific answer and, for other products, the page that says it. */
export type Cell = { text: string; source?: string }
export type Cells = Record<RowId, Cell>

import { cells } from "./compare/shared"

/** Paperboat's own answers: what is verified on Linux, macOS and Windows. */
export const paperboat = {
  name: "Paperboat",
  cells: cells(
    {},
    {
      terminal_persistent: ["Yes, sessions keep running on the machine"],
      terminal_replay: ["Yes, replays what you missed on reconnect"],
      terminal_browser: ["Yes, in the web console"],
      terminal_share: ["Yes, view-only or interactive, by invite"],
      terminal_record: ["Yes, on every plan, and share one by link"],
      terminal_paste: ["Yes, pasted images arrive on the machine"],
      exec: ["Yes, pb exec, with exit codes"],
      ssh_keys: ["Yes, keys and host trust handled"],
      ssh_tools: ["Yes, pb ssh, scp, sftp, rsync and plain ssh"],
      ssh_vscode: ["Yes, through generated SSH host names"],
      files_send: ["Yes, pb send, files and folders, resumes"],
      files_inbox: ["Yes, an Inbox on each machine"],
      files_large: ["Yes, no size limit when direct"],
      env_secrets: ["Yes, end-to-end encrypted"],
      env_where: ["Terminals, pb exec, scripts, plain SSH and VS Code"],
      config_sync: ["Yes, from your Git repository"],
      tunnel_quick: ["Yes, pb 3000; open to anyone from Pro"],
      tunnel_inspect: ["Yes, request logs, inspector and replay, in pb and the console"],
      tunnel_private: ["Yes, just you, listed people, your team or anyone"],
      tunnel_permanent: ["Yes, names that stay"],
      tunnel_domains: ["Yes, on every plan"],
      tunnel_protocols: ["HTTP/1–3, WebSocket, gRPC, TLS passthrough, TCP and UDP"],
      tunnel_dns: ["Yes, add the records Paperboat shows; certificates issued"],
      private_network: ["Yes, every port by name, TCP and UDP, end to end"],
      private_names: ["Yes, by port or name, on your domain too"],
      network_subnet: ["Yes, a port, a LAN host or a whole subnet; no pb needed on them"],
      network_exit: ["Programs using the system proxy; every app on Android"],
      no_client: ["Yes, on computers; works next to any VPN"],
      containers: ["Yes, with the same local addresses and no added capabilities"],
      setup_one_line: ["Yes, recipes: access, secrets, config, tunnels"],
      encryption_native: ["End to end; direct when possible"],
      encryption_public: ["TLS at Paperboat's edge, or passed through to you"],
      teams: ["Yes, on Team: five roles"],
      sso: ["OIDC and SCIM on Team, SAML add-on; OIDC sign-in free self-hosted"],
      audit_log: ["Yes, on every plan; network flow logs on Pro and Team"],
      audit_stream: ["Yes, CSV and JSON, your server or S3, on Team"],
      record_archive: ["Yes, by rule, encrypted, on Team"],
      machine_approval: ["Yes, on Team"],
      access_rules: ["Yes, a policy file with groups, tags and deny rules"],
      api_tokens: ["Yes, scoped API tokens that expire"],
      selfhost: ["All of it, free with no plan limits, or only your own region"],
      outage: ["Open sessions and direct traffic continue"],
      updates: ["Yes, terminals reconnect to the same shell"],
      automation: ["Yes, --json and exit codes, scoped tokens"],
      mcp: ["Yes, commands, files, terminals and tunnels"],
      platforms: ["Linux, macOS, Windows; Android app"],
      pricing_model: ["By bandwidth through our servers; Team per seat"],
      free_tier: ["100 machines, 10 links at once, 5 GB/mo, never cut off"],
    },
  ),
  pricing: [
    "Free: $0, 100 machines, 10 tunnels at once, 5 GB/mo hosted bandwidth",
    "Pro: $8 a month or $80 a year, 100 GB/mo",
    "Team: $15 per seat a month or $150 a year, 100 GB/mo per seat",
    "Free web links open to you and people you add; from Pro, to anyone",
    "Extra bandwidth $5 per 100 GB; direct traffic and your own relays and edges $0",
    "Self-hosted: free, with no plan limits",
  ],
}

/** A short answer about the other product, and the page of theirs that says it. */
export type Sourced = { text: string; source?: string }
/** One point on a comparison page: a few words, then a sentence or two. */
export type Point = { title: string; body: string; source?: string }

export type Product = {
  slug: string
  /** The product's name as in "Paperboat vs Tailscale" and the /compare columns. */
  label: string
  /** One line for lists of comparisons: what moving to Paperboat gets you. */
  tagline: string
  /** The meta description: 70 to 125 characters. */
  description: string
  /** Two sentences under the title: what each is for, and whether you can use both. */
  verdict: string
  /** Who should pick the other product, honestly, and who should pick Paperboat: 3 or 4 lines each. */
  pickThem: string[]
  pickUs: string[]
  /** The 8 to 10 rows that matter for this product, with sentence answers. */
  glance: { label: string; them: Sourced; us: string }[]
  /** What Paperboat gives you that this product doesn't: 3 to 6 points. */
  gains: Point[]
  /** What this product does better than Paperboat: 2 to 4 points, honestly. */
  theyWin: Point[]
  /** How the two work side by side, when they do. */
  together?: string
  /** Every row of the full table (sections above). */
  cells: Cells
  pricing: { lines: string[]; source: string }
  /** Moving to Paperboat: 3 to 5 steps; at most one step on the page carries a command. */
  switching: { text: string; code?: string }[]
  faq: { q: string; a: string }[]
}

// Each product lives in its own file in ./compare/, exporting one Product; a file that isn't there
// yet is simply left out.
const files = import.meta.glob<Record<string, Product>>("./compare/*.ts", { eager: true })
const bySlug = new Map(
  Object.values(files)
    .flatMap((module) => Object.values(module))
    .filter(
      (value): value is Product => typeof value === "object" && value !== null && "slug" in value && "glance" in value,
    )
    .map((product) => [product.slug, product]),
)
/** In the order people arrive from them. */
const order = ["tailscale", "ngrok", "cloudflare-tunnel", "teleport", "netbird", "pangolin", "diy"]
export const products: Product[] = order.flatMap((slug) => bySlug.get(slug) ?? [])

/** The default comparison on /compare (?vs= overrides it). */
export const defaultPicks = ["tailscale", "ngrok"]

/** The nav and footer list the long-form pages. */
export const compares = products
