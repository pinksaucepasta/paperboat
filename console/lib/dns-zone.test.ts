import { afterEach, expect, mock, test } from "bun:test"
import { recordName } from "@/lib/dns-zone"

mock.module("server-only", () => ({}))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
const { dnsZone, findZone } = await import("@/lib/server/dns-zone")

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

test("a record's name is relative to the zone it goes in", () => {
  expect(recordName("*.home.example.test", "example.test")).toBe("*.home")
  expect(recordName("_paperboat.home.example.test", "home.example.test")).toBe("_paperboat")
  expect(recordName("example.test", "example.test")).toBe("@")
  expect(recordName("*.notexample.test", "example.test")).toBe("*.notexample.test")
  expect(recordName("*.home.example.test")).toBe("*.home.example.test")
})

test("the zone is the nearest name with an SOA record, and unknown when DNS does not answer", async () => {
  const soa =
    (zones: string[], failing = "") =>
    async (name: string) => {
      if (name === failing) throw Object.assign(new Error(), { code: "ETIMEOUT" })
      if (!zones.includes(name)) throw Object.assign(new Error(), { code: "ENODATA" })
    }
  expect(await findZone("home.example.test", soa(["example.test"]))).toBe("example.test")
  expect(await findZone("home.example.test", soa(["home.example.test", "example.test"]))).toBe("home.example.test")
  expect(await findZone("home.example.test", soa(["example.test"], "home.example.test"))).toBeUndefined()
  expect(await findZone("example.test", soa([]))).toBeUndefined()
  let asked = 0
  await findZone(`${"a.".repeat(100)}test`, async () => {
    asked++
    throw Object.assign(new Error(), { code: "ENODATA" })
  })
  expect(asked).toBe(10)
})

test("only a signed-in person may ask, and only about a domain", async () => {
  const ask = (domain: string) => dnsZone(new Request(`http://console.example.test/api/dns-zone?domain=${domain}`))
  let asked = 0
  globalThis.fetch = (async () => {
    asked++
    return new Response("", { status: 401 })
  }) as unknown as typeof fetch
  expect((await ask("example.test")).status).toBe(401)
  expect((await ask("not%20a%20domain")).status).toBe(400)
  expect(asked).toBe(1)
})
