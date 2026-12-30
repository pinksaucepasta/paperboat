import { expect, test } from "bun:test"
import { isTelling, plainName } from "@/lib/setup-settings"

test("a setting has a plain name", () => {
  for (const [name, plain] of [
    ["PAPERBOAT_DOMAIN", "Domain"],
    ["PAPERBOAT_DNS_PROVIDER", "DNS provider"],
    ["PAPERBOAT_DNS_CLOUDFLARE_TOKEN", "DNS Cloudflare token"],
    ["PAPERBOAT_DATABASE_DSN_FILE", "Database"],
    ["PAPERBOAT_BACKUP_SCHEDULE", "Backup schedule"],
    ["PAPERBOAT_GITHUB_APP_ID", "GitHub app ID"],
  ])
    expect(plainName(name)).toBe(plain)
})

test("empty and default settings are left out, secrets are not", () => {
  const shown = (name: string, value?: string, secret = false) => isTelling({ name, value, secret })
  expect(shown("PAPERBOAT_DOMAIN", "boat.example.test")).toBe(true)
  expect(shown("PAPERBOAT_SUPPORT_EMAIL", "")).toBe(false)
  expect(shown("PAPERBOAT_TELEMETRY", "on")).toBe(false)
  expect(shown("PAPERBOAT_TELEMETRY", "off")).toBe(true)
  expect(shown("PAPERBOAT_DNS_CLOUDFLARE_TOKEN", undefined, true)).toBe(true)
})
