// What a server with its own accounts answers on top of fixture.mts, for the pictures of its pages: a session whose name
// ends in "-selfhost" sees it. Nothing real is read or sent.
const now = Date.now()
const ago = (ms) => new Date(now - ms).toISOString()
const ahead = (ms) => new Date(now + ms).toISOString()
const minute = 60_000
const hour = 60 * minute
const day = 24 * hour
const GB = 1e9

export const selfhostFeatures = ["own_accounts", "pbh", "mail", "server_storage", "personal_bucket"]

const rules = {
  registrations: "list",
  registration_list: ["*@example.test", "203.0.113.0/24"],
  automatic_approval: false,
  team_creation: "admins",
  password: true,
  second_factor_required: false,
  session_days: 30,
  sign_in_ranges: [],
  admin_ranges: ["203.0.113.0/24"],
}

const provider = {
  provider_id: "company",
  name: "Pocket ID",
  issuer: "https://id.example.test",
  client_id: "paperboat",
  on: true,
  registrations: true,
  trusts_email: true,
  callback_url: "https://app.boat.example.test/login/provider/company",
  admin_callback_url: "https://admin.boat.example.test/login/provider/company",
  sign_out_url: "https://api.boat.example.test/v1/auth/providers/company/sign-out",
}

const disks = (used) => [{ path: "/", used_bytes: used * GB, bytes: 80 * GB }]
const machine = (machine_id, name, parts, used, extra = {}) => ({
  machine_id,
  name,
  parts,
  version: "2026.12.30",
  address: `${name}.boat.example.test`,
  last_report_at: ago(20_000),
  silent: false,
  cpu_percent: 12,
  memory_used_bytes: 2.1 * GB,
  memory_bytes: 8 * GB,
  disks: disks(used),
  certificates: [{ name: "api.boat.example.test", expires_at: ahead(61 * day) }],
  problems: 0,
  open_problems: [],
  ...extra,
})

const step = (part, name, state, version, extra = {}) => ({ part, name, state, version, ...extra })

/** @type {Record<string, unknown>} */
export const selfhostReads = {
  "/v1/auth/options": {
    password: true,
    registrations: "list",
    providers: [{ provider_id: "company", name: "Pocket ID" }],
    mail: true,
    passkeys: true,
  },
  "/v1/admin/settings/sign-in": { rules, your_address: "203.0.113.24", mail: true, password_only: 3, waiting: 2 },
  "/v1/admin/settings/sign-in/providers": {
    items: [provider],
    next: {
      provider_id: "0123456789abcdef",
      callback_url: "https://app.boat.example.test/login/provider/0123456789abcdef",
      admin_callback_url: "https://admin.boat.example.test/login/provider/0123456789abcdef",
      sign_out_url: "https://api.boat.example.test/v1/auth/providers/0123456789abcdef/sign-out",
    },
  },
  "/v1/admin/settings/github": { source: "none", people: 3, teams: 1 },
  "/v1/admin/settings/mail": {
    on: true,
    host: "smtp.example.test",
    port: 587,
    username: "boat@example.test",
    sender: "Paperboat <boat@example.test>",
  },
  "/v1/admin/settings/links": { support_email: "help@example.test", privacy_url: "", status_url: "" },
  "/v1/admin/settings/analytics": {
    events_host: "https://eu.i.posthog.com",
    events_key: "phc_fixture",
    host: "https://eu.posthog.com",
    project_id: "12345",
  },
  "/v1/admin/settings/storage": {
    place: "s3",
    has_here: true,
    endpoint: "https://s3.eu.example.test",
    region: "eu",
    bucket: "boat-files",
    path_style: false,
    access_key: "AKFIXTURE",
  },
  "/v1/admin/settings/backups": { schedule: "0 1 * * *", any_second: false, keep_days: 14, state: "on" },
  "/v1/admin/settings/logs": { audit_days: 365, network_days: 90 },
  "/v1/admin/settings/file": {
    settings: [
      { name: "PAPERBOAT_DOMAIN", value: "boat.example.test", secret: false },
      { name: "PAPERBOAT_REGION_NAME", value: "Mumbai", secret: false },
      { name: "PAPERBOAT_REGION_ID", value: "mumbai", secret: false },
      { name: "PAPERBOAT_NODE_ID", value: "mumbai-1", secret: false },
      { name: "PAPERBOAT_DNS_PROVIDER", value: "Cloudflare", secret: false },
      { name: "PAPERBOAT_DNS_CLOUDFLARE_TOKEN", secret: true },
      { name: "PAPERBOAT_RELEASE_CHANNEL", value: "beta", secret: false },
      { name: "PAPERBOAT_SENTRY_DSN", value: "tracker.example.test", secret: false },
      { name: "PAPERBOAT_BACKUP_TO_TYPE", value: "S3 bucket acme-backups at s3.eu.example.test", secret: false },
      { name: "PAPERBOAT_TELEMETRY", value: "on", secret: false },
    ],
  },
  "/v1/admin/updates": {
    version: "2026.12.30",
    channel: "stable",
    available: { version: "2027.01.06", published_at: ago(2 * day), notes_url: "https://example.test/notes" },
    own_nodes_behind: 2,
    settings: { automatic: false, region_order: ["fra", "bom", "iad"] },
    run: {
      run_id: "run_1",
      version: "2026.12.30",
      state: "failed",
      started_at: ago(hour),
      can_retry: true,
      can_continue: true,
      steps: [
        step("prepare", "Backup and pbh", "updated", "2026.12.30"),
        step("server", "Server", "updated", "2026.12.30"),
        step("region", "Frankfurt", "updated", "2026.12.30", { region: "fra" }),
        step("region", "Mumbai", "failed", "2026.12.23", {
          region: "bom",
          message: "edge-2 did not answer on port 443 after the update",
        }),
        step("region", "Virginia", "waiting", "2026.12.23", { region: "iad" }),
        step("console", "Console", "waiting", "2026.12.23"),
        step("admin", "Admin panel", "waiting", "2026.12.23"),
      ],
    },
  },
  "/v1/admin/updates/check": {
    ready: true,
    short_stop: false,
    checks: [
      { name: "machines", ok: true, message: "All 4 machines answer." },
      { name: "images", ok: true, message: "The images can be downloaded." },
      { name: "backup", ok: true, message: "The last backup is from today." },
      { name: "room", ok: true, message: "There is room for a second server." },
    ],
  },
  "/v1/admin/main-servers": {
    machines: [
      machine("m1", "box-1", ["server", "console", "admin", "node"], 33),
      machine("m2", "db-1", ["database"], 50, { backup: { last_good_at: ago(9 * hour) } }),
      machine(
        "machine_f430af19-db74-4e36-8600-c860ff209681",
        "staging-frankfurt-watcher-with-a-very-long-name-01",
        ["watcher"],
        8,
        {
          version: "2026.12.26.1",
          address: "staging-frankfurt-watcher-with-a-very-long-name-01.boat.example.test",
          certificates: [
            {
              name: "admin-internal-control-plane.staging.frankfurt.boat.example.test",
              expires_at: ahead(61 * day),
            },
          ],
        },
      ),
    ],
    elsewhere: [{ kind: "storage", address: "s3.example.test", reachable: true, answer_ms: 38 }],
  },
  "/v1/admin/bell": { notices: [], read: [] },
  "/v1/admin/problems": {
    checked_at: ago(30_000),
    mail: true,
    open: [
      {
        problem_id: "p1",
        key: "check:p1",
        title: "Disk on db-1 is 82% full",
        detail: "Backups stop when it is full.",
        link: "/servers",
        level: "today",
        since: ago(5 * hour),
      },
      {
        problem_id: "p4",
        key: "check:p4",
        title: "2 people wait for approval",
        detail: "Users. Approve or decline them.",
        link: "/users?state=waiting",
        level: "later",
        since: ago(20 * minute),
      },
      {
        problem_id: "p2",
        key: "check:p2",
        title: "Version 2027.01.06 is available",
        detail: "Automatic updates are off. Open Settings, Updates to install it.",
        link: "/settings?tab=updates",
        level: "later",
        since: ago(hour),
      },
    ],
    fixed: [
      {
        problem_id: "p3",
        key: "check:p3",
        title: "Certificate for s3.boat.example.test",
        detail: "Renewed.",
        level: "today",
        since: ago(2 * day),
        ended: ago(day),
      },
    ],
  },
  "/v1/admin/main-servers/join-codes": {
    command: "curl -fsSL https://get.example.test/selfhost | sh -s -- --join pbj_Q4M2-7KXA-N9RT",
    expires_at: ahead(hour),
  },
  "/v1/auth/links/inspect": {
    kind: "first_admin",
    expires_at: ahead(hour),
    email: "lisa@example.test",
    needs_name: true,
    needs_password: true,
  },
}
