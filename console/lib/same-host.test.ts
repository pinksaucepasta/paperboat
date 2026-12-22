import { expect, test } from "bun:test"
import { sameHost } from "@/lib/same-host"

test("a stored secret stays with its host and port", () => {
  expect(sameHost("https://siem.example.test/a", "https://SIEM.example.test/b")).toBe(true)
  expect(sameHost("https://siem.example.test", "https://siem.example.test:8443")).toBe(false)
  expect(sameHost("https://siem.example.test", "https://other.example.test")).toBe(false)
  expect(sameHost("https://siem.example.test", "")).toBe(false)
})
