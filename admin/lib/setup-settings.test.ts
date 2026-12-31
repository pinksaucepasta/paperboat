import { expect, test } from "bun:test"
import { isTelling, plainName, reason } from "@/lib/setup-settings"

test("a setting has a plain name", () => {
  for (const [name, plain] of [
    ["PAPERBOAT_DOMAIN", "Domain"],
    ["PAPERBOAT_DNS_PROVIDER", "DNS provider"],
    ["PAPERBOAT_DNS_CLOUDFLARE_TOKEN", "DNS Cloudflare token"],
    ["PAPERBOAT_DATABASE_DSN_FILE", "Database"],
    ["PAPERBOAT_BACKUP_TO_TYPE", "Backups go to"],
    ["PAPERBOAT_GITHUB_APP_ID", "GitHub app ID"],
  ])
    expect(plainName(name)).toBe(plain)
})

test("empty and default settings are left out, secrets are not", () => {
  const shown = (name: string, value?: string, secret = false) => isTelling({ name, value, secret })
  expect(shown("PAPERBOAT_DOMAIN", "boat.example.test")).toBe(true)
  expect(shown("PAPERBOAT_REGION_NAME", "")).toBe(false)
  expect(shown("PAPERBOAT_TELEMETRY", "on")).toBe(false)
  expect(shown("PAPERBOAT_TELEMETRY", "off")).toBe(true)
  expect(shown("PAPERBOAT_DATABASE_DSN", undefined, true)).toBe(true)
  expect(shown("PAPERBOAT_DNS_PROVIDER", "cloudflare")).toBe(true)
  expect(shown("PAPERBOAT_DNS_CLOUDFLARE_TOKEN", undefined, true)).toBe(false)
  expect(shown("PAPERBOAT_RELEASE_CHANNEL", "beta")).toBe(false)
})

test("a setting says why it is in the file", () => {
  expect(reason("PAPERBOAT_DATABASE_DSN_FILE")).toContain("stored there")
  expect(reason("PAPERBOAT_ENCRYPTION_KEY")).toContain("protects")
  expect(reason("PAPERBOAT_SERVER_URL")).toContain("Names and certificates")
  expect(reason("PAPERBOAT_ENV")).toContain("when it starts")
})
