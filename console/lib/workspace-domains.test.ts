import { expect, test } from "bun:test"
import { domainStatus, type WorkspaceDomain } from "./workspace-domains"

const day = 24 * 60 * 60 * 1000
const domain = (certificate: WorkspaceDomain["certificate"]) =>
  ({ state: "verified", records: [], certificate }) as unknown as WorkspaceDomain
const failure = { code: "issuer_unavailable", message: "Getting a certificate failed." }
const ends = (from: number) => new Date(Date.now() + from).toISOString()

test("a failed renewal says so while the certificate still serves", () => {
  expect(domainStatus(domain({ state: "ready", expires_at: ends(13 * day), failure })).label).toBe("Renewal failed")
})

test("Certificate failed only when none serves", () => {
  expect(domainStatus(domain({ state: "ready", expires_at: ends(-day), failure })).label).toBe("Certificate failed")
  expect(domainStatus(domain({ state: "failed", failure })).label).toBe("Certificate failed")
  expect(domainStatus(domain({ state: "ready", expires_at: ends(day) })).label).toBe("Ready")
})
