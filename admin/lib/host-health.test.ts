import { expect, test } from "bun:test"
import { openAlerts, pick, type Reports } from "@/lib/host-health"

const now = Date.parse("2026-11-20T10:00:00Z")
const fresh = "2026-11-20T09:59:00Z"
const report = (source: string, payload: object, reported_at = fresh) => ({ source, payload, reported_at }) as Reports[number]

test("normal resources and a green canary raise nothing", () => {
  const reports = [
    report("hosts", { stale_after_seconds: 300, hosts: { db: { unreachable: false, resources: { memory: { percent: 40, level: "normal" } } } } }),
    report("canary", { stale_after_seconds: 300, red: false, red_since: null, failing: {}, last: null, account_last: null }),
  ]
  expect(openAlerts(reports, now)).toEqual([])
})

test("resource levels, unreachable hosts and failing canary steps are alerts, critical first", () => {
  const reports = [
    report("hosts", { stale_after_seconds: 300, hosts: {
      db: { unreachable: false, resources: { memory: { percent: 85, level: "warning" }, "disk /": { percent: 95, level: "critical" } } },
      edge: { unreachable: true, resources: {} } } }),
    report("canary", { stale_after_seconds: 300, red: true, red_since: "2026-11-20T09:50:00Z", failing: { exec_a_to_b: 3 },
      last: { started: "t", finished: "t", ok: false, steps: [{ step: "exec_a_to_b", ok: false, error: "machine unreachable" }] }, account_last: null }),
  ]
  const alerts = openAlerts(reports, now)
  expect(alerts.map((a) => a.id)).toEqual(["db:disk /", "unreachable:edge", "canary:exec_a_to_b", "db:memory"])
  expect(alerts[2].body).toBe("Failed 3 runs in a row: machine unreachable.")
})

test("a pool of public port numbers that fills up is an alert", () => {
  const reports = [report("ports", { pools: { "paperboat-1": { percent: 72.5, level: "warning" }, "paperboat-2": { percent: 3, level: "normal" } } })]
  const alerts = openAlerts(reports, now)
  expect(alerts.map((a) => [a.id, a.level])).toEqual([["ports:paperboat-1", "warning"]])
  expect(alerts[0].body).toStartWith("72.5% of this pool")
})

test("a reporter that went quiet is an alert; a source that never reported is not", () => {
  const old = "2026-11-20T09:40:00Z"
  expect(openAlerts([report("hosts", { stale_after_seconds: 300, hosts: {} }, old)], now).map((a) => a.id)).toEqual(["hosts-stale"])
  expect(openAlerts([], now)).toEqual([])
  expect(openAlerts([report("canary", { red: true, failing: {} }, fresh)], now)).toEqual([])
})

test("an automatic rollback is an alert until a deploy stays", () => {
  const rolledBack = report("deploy", { rolled_back: true, kept_migrated: false, what: "server 2", reason: "no green canary run within 300 s of the switch", deploy_failed: false, green_after: true, rollback_ok: true, at: fresh })
  const alerts = openAlerts([rolledBack], now)
  expect(alerts.map((a) => a.id)).toEqual(["deploy:rolled-back"])
  expect(alerts[0].level).toBe("critical")
  expect(alerts[0].title).toBe("A deploy was rolled back automatically")
  expect(alerts[0].body).toContain("Fix the cause and deploy again")
  expect(openAlerts([report("deploy", { rolled_back: false, kept_migrated: false, what: "server 2", at: fresh })], now)).toEqual([])
})

test("a deploy kept on the migrated schema is a roll-forward alert", () => {
  const kept = report("deploy", { rolled_back: false, kept_migrated: true, what: "server 2", at: fresh })
  const alerts = openAlerts([kept], now)
  expect(alerts.map((a) => a.id)).toEqual(["deploy:kept-migrated"])
  expect(alerts[0].level).toBe("critical")
  expect(alerts[0].body).toContain("Deploy a fix forward")
})

test("whatever a reporter sends, the panel does not throw and malformed parts read as absent", () => {
  const hostile = [
    report("hosts", { hosts: { evil: {} } }), report("canary", { red: true }),
    report("deploy", { rolled_back: true, what: "x", at: "not-a-date" }),
  ]
  expect(() => openAlerts(hostile, now)).not.toThrow()
  expect(openAlerts(hostile, now).map((a) => [a.id, a.since])).toEqual([["deploy:rolled-back", undefined]])
  for (const payload of [{}, { hosts: null }, { hosts: { a: { resources: null } } }, { red: true, failing: { x: 1 }, last: { steps: {} } }, { failing: [1] }, [], "x", null]) {
    for (const source of ["hosts", "canary", "deploy"]) expect(() => openAlerts([{ source, payload, reported_at: fresh } as unknown as Reports[number]], now)).not.toThrow()
  }
  expect(openAlerts([report("canary", { red: true, failing: { x: 1 }, last: { steps: {} } })], now).map((a) => a.id)).toEqual(["canary:x"])
  expect(openAlerts([{ source: "hosts", payload: { hosts: {} }, reported_at: "bad" } as Reports[number]], now)).toEqual([])
  // the canary view renders last.finished: only a real date reaches it
  for (const last of [{}, [], { finished: "not-a-date" }]) expect(pick([report("canary", { last })], "canary")!.payload.last!.finished).toBe("")
  expect(pick([report("canary", { last: { finished: fresh } })], "canary")!.payload.last!.finished).toBe(fresh)
  // __proto__ is dropped, not assigned; sizes and percentages are bounded
  const parsed = JSON.parse('{"hosts":{"__proto__":{"unreachable":true},"db":{"resources":{"cpu":{"percent":900,"level":"critical"}}}}}')
  const hosts = pick([report("hosts", parsed)], "hosts")!.payload.hosts
  expect(Object.keys(hosts)).toEqual(["db"])
  expect(hosts.db.resources.cpu.percent).toBe(100)
  expect(Object.keys(pick([report("hosts", { hosts: Object.fromEntries(Array.from({ length: 500 }, (_, i) => [`h${i}`, {}])) })], "hosts")!.payload.hosts).length).toBe(100)
})
