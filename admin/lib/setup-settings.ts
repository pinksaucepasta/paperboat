/** Names that say more than their variable does. */
const names: Record<string, string> = {
  PARTS: "Runs on this machine",
  ADDRESS: "Address of this machine",
  OPERATOR_EMAIL: "First admin",
  TUNNEL_BASE_DOMAIN: "Tunnel domain",
  LOCAL_ACCESS_BASE_DOMAIN: "Private access domain",
  BACKUP_KEEP_DAYS: "Days backups are kept",
  BACKUP_ANY_SECOND: "Back up every change",
  DATABASE_DSN: "Database",
  TELEMETRY: "Error reports to Paperboat",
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
  POSTHOG: "PostHog",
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
  BACKUP_ANY_SECOND: "false",
  DEBUG: "0",
  ENV: "production",
  RELEASE_CHANNEL: "stable",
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

/** Whether a setting tells somebody something: it has a value, and not the one it has anyway. */
export const isTelling = ({ name, value, secret }: { name: string; value?: string; secret: boolean }) =>
  secret || (Boolean(value) && value !== defaults[bare(name)])
