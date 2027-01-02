/** Names that say more than their variable does. */
const names: Record<string, string> = {
  PARTS: "Runs on this machine",
  ADDRESS: "Address of this machine",
  OPERATOR_EMAIL: "First admin",
  TUNNEL_BASE_DOMAIN: "Tunnel domain",
  LOCAL_ACCESS_BASE_DOMAIN: "Private access domain",
  BACKUP_TO_TYPE: "Backups go to",
  BACKUP_ALSO_TO_TYPE: "Backups also go to",
  DATABASE_DSN: "Database",
  TELEMETRY: "Error reports to Paperboat",
  SENTRY_DSN: "Error tracker",
  ERROR_TRACKER_HOST: "Error tracker",
}

/** How a word of a variable name is written where lower case is wrong. */
const words: Record<string, string> = {
  API: "API",
  CIDRS: "ranges",
  CLOUDFLARE: "Cloudflare",
  DNS: "DNS",
  DSN: "DSN",
  GITHUB: "GitHub",
  HTTP: "HTTP",
  HTTPS: "HTTPS",
  ID: "ID",
  IP: "IP",
  MCP: "MCP",
  S3: "S3",
  SENTRY: "Sentry",
  SMTP: "SMTP",
  SSH: "SSH",
  STRIPE: "Stripe",
  URL: "address",
  WORKOS: "WorkOS",
}

/** What a setting is without its line in the file. */
const defaults: Record<string, string> = {
  DEBUG: "0",
  ENV: "production",
  TELEMETRY: "on",
}

const bare = (name: string) => name.replace(/^PAPERBOAT_/, "").replace(/_FILE$/, "")

/** PAPERBOAT_DNS_PROVIDER as "DNS provider". */
export function plainName(name: string): string {
  const key = bare(name)
  const text =
    names[key] ??
    key
      .split("_")
      .map((word) => words[word] ?? word.toLowerCase())
      .join(" ")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/** Why it stands in the file and not on this page; the first that fits. */
const reasons: [RegExp, string][] = [
  [/^(SENTRY|ERROR_TRACKER)_|^TELEMETRY$/, "Errors are reported while the database is down, too."],
  [/^BACKUP_/, "Backups go on while the server is down."],
  [/^DATABASE_/, "This page’s settings are stored there."],
  [/_PROXY$|^TRUSTED_PROXY/, "The server reaches the internet with it before it starts."],
  [/^DNS_|^CERTIFICATES_/, "This page needs its certificate first."],
  [/^OPERATOR_EMAIL$/, "Used once, for the first sign-in."],
  [/^LOG_|^DEBUG$/, "The machine’s own log follows it."],
  [/KEY|SECRET/, "It protects what this page stores."],
  [/IMAGE|REGISTRY/, "The server is installed from it."],
  [/^(PARTS|JOIN|REGION_|NODE_)/, "The machine is set up by it."],
  [/DOMAIN|ORIGIN|ADDRESS|URL$|^SSH_ENDINGS$|^STORAGE_HOST$/, "Names and certificates are made from it."],
]

export const reason = (name: string) =>
  reasons.find(([fits]) => fits.test(bare(name)))?.[1] ?? "The server reads it when it starts."

/** Not shown at all: the update channel, and what signs in to the DNS provider (the provider itself is). */
const unshown = /^RELEASE_CHANNEL$|^DNS_(?!PROVIDER$)/

/** Whether a setting tells somebody something: it is shown, has a value, and not the one it has anyway. */
export const isTelling = ({ name, value, secret }: { name: string; value?: string; secret: boolean }) =>
  !unshown.test(bare(name)) && (secret || (Boolean(value) && value !== defaults[bare(name)]))

type Setting = { name: string; value?: string; secret: boolean }

/** The settings with one line for the error tracker that pbh runs, saying where; its address follows when somebody chose one. */
export function withTracker(settings: Setting[], machines: { name: string; parts: string[] }[] = []): Setting[] {
  const machine = machines.find((each) => each.parts.includes("tracker"))
  if (!machine) return settings
  const name = "PAPERBOAT_ERROR_TRACKER_HOST"
  const where = machine.parts.includes("server") ? "On this machine" : machine.name
  const address = settings.find((each) => each.name === name)?.value
  return [
    ...settings.filter((each) => each.name !== name),
    { name, value: address ? `${where}, ${address}` : where, secret: false },
  ]
}
