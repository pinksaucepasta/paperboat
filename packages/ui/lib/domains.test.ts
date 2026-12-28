import { expect, test } from "bun:test"
import { domainStatus, recordName, type Domain } from "./domains"

const day = 24 * 60 * 60 * 1000
const domain = (certificate: Domain["certificate"], dns_health?: Domain["dns_health"]) =>
  ({ state: "verified", purpose: "tunnels", records: [], certificate, dns_health }) as unknown as Domain
const failure = { code: "issuer_unavailable", message: "Getting a certificate failed." }
const ends = (from: number) => new Date(Date.now() + from).toISOString()

test("a verified domain follows dns_health instead of showing Ready", () => {
  const ready = { state: "ready", expires_at: ends(day) }
  expect(domainStatus(domain(ready, "healthy"))).toEqual({ tone: "ok", label: "Ready" })
  expect(domainStatus(domain(ready, "wrong_address"))).toEqual({ tone: "bad", label: "DNS record points elsewhere" })
  expect(domainStatus(domain(ready, "missing"))).toEqual({ tone: "bad", label: "DNS record missing" })
  expect(domainStatus(domain(ready, "checking"))).toEqual({ tone: "wait", label: "Waiting for DNS" })
})

test("a failed renewal says so while the certificate still serves", () => {
  expect(domainStatus(domain({ state: "ready", expires_at: ends(13 * day), failure })).label).toBe("Renewal failed")
})

test("Certificate failed only when none serves", () => {
  expect(domainStatus(domain({ state: "ready", expires_at: ends(-day), failure })).label).toBe("Certificate failed")
  expect(domainStatus(domain({ state: "failed", failure })).label).toBe("Certificate failed")
  expect(domainStatus(domain({ state: "ready", expires_at: ends(day) })).label).toBe("Ready")
})

test("a record's name is relative to the zone it goes in", () => {
  expect(recordName("*.home.example.test", "example.test")).toBe("*.home")
  expect(recordName("_paperboat.home.example.test", "home.example.test")).toBe("_paperboat")
  expect(recordName("example.test", "example.test")).toBe("@")
  expect(recordName("*.notexample.test", "example.test")).toBe("*.notexample.test")
  expect(recordName("*.home.example.test")).toBe("*.home.example.test")
})
