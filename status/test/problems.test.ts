import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { nextErrors, parseSummary, parseUsage } from "../lib/hub.ts"
import { advance, daysLeft, dueMorning, dueNow, findings, GROUP_WAIT, HOSTS, LINES, MAIL_GAP, MARGIN, MORNING_UTC, morningOf, RULES, SETTLE, SILENT, type ErrorsState, type Level, type Problem, type Unit, type World } from "../lib/problems.ts"

const NOW = Date.UTC(2026, 11, 23, 12), MIN = 60_000
const unit = (id: string, over: Partial<Unit> = {}): Unit => ({ id, name: id, state: "operational", since: NOW - 9 * MIN, component: "api", component_name: "Sign-in & API", ...over })
const edge = (id: string, region: string, over: Partial<Unit> = {}) => unit(`edge:${id}`, { name: id, component: "edges", component_name: "Tunnels", role: "edge", region, region_name: region.toUpperCase(), ...over })
const world = (over: Partial<Omit<World, "sources">> & { sources?: Record<string, [number, unknown]> } = {}): World =>
  ({ now: NOW, outside: true, units: [unit("api_health")], open: new Map(), disks: {}, ...over, sources: new Map(Object.entries(over.sources ?? {}).map(([k, [seen, state]]) => [k, { seen, state }])) })
const keys = (w: World) => findings(w).map((f) => `${f.level} ${f.key}`)
const host = (usage: object, backup?: object): [number, unknown] => [NOW - MIN, { usage, backup }]
const problem = (over: Partial<Problem> = {}): Problem => ({ seq: 1, key: "k", source: "site", title: "t", detail: "d", link: "", level: "now", since: NOW - 5 * MIN, ended: null, shown: 1, mailed: 0, muted: 0, ...over })

test("nothing wrong is an empty list", () => {
  assert.deepEqual(findings(world({ sources: { server: host({ cpu: 20, memory: 40, disks: { "/": 30 } }), db: host({ disks: { "/": 79 } }, { at: NOW, last: NOW, problems: {} }), github: [NOW, {}], errors: [NOW, {}], deploy: [NOW - 9e9, { result: "kept" }] } })), [])
})

test("a site that is down is urgent and stays one problem until it is green; slow is only listed", () => {
  assert.deepEqual(keys(world({ units: [unit("api_health", { state: "major" }), unit("api_read")] })), ["now site:api"])
  const open = new Map<string, Level>([["site:api", "now"]])
  for (const state of ["degraded", "delayed"] as const) assert.deepEqual(keys(world({ units: [unit("a", { state }), unit("b")], open })), ["now site:api"]) // one pass is not green, no answer is not green
  assert.deepEqual(keys(world({ units: [unit("a", { state: "degraded" }), unit("b")] })), ["later slow:api"])
  assert.deepEqual(keys(world({ units: [unit("a", { state: "delayed" })] })), ["today silent:site"]) // the Worker itself cannot look
})

test("one node of several is for the morning, a whole region is urgent and is one problem", () => {
  assert.deepEqual(keys(world({ units: [edge("a", "eu", { state: "major" }), edge("b", "eu")] })), ["today node:edge:a"])
  assert.deepEqual(keys(world({ units: [edge("a", "eu", { state: "major" }), edge("b", "eu", { state: "major" }), edge("c", "us")] })), ["now region:eu"])
  const relay = edge("r", "eu", { id: "relay:r", role: "relay", state: "major" })
  assert.equal(findings(world({ units: [edge("a", "eu", { state: "major" }), relay] }))[0].title, "Edges and relays in EU are down")
})

test("silence: a machine that still answers from outside only stopped reporting; one that does not is down", () => {
  const late: [number, unknown] = [NOW - 4 * MIN, { usage: { disks: { "/": 95 } } }]
  let f = findings(world({ sources: { server: late } }))
  assert.deepEqual([f[0].title, f[0].level, f[0].since], ["Server stopped reporting", "today", NOW - 4 * MIN])
  f = findings(world({ units: [unit("api_health", { state: "major" })], sources: { server: late } }))
  assert.deepEqual(f.map((x) => [x.title, x.level]), [["Sign-in & API is down", "now"], ["Server is not answering", "now"]])
  assert.deepEqual(keys(world({ sources: { nodes: [NOW - 4 * MIN, { machines: [{ id: "m", name: "M", nodes: ["a"], seen: NOW - 60 * MIN, usage: {} }] }] } })), ["today silent:nodes"]) // an old summary says nothing about the machines in it
  const machine = { id: "m", name: "EU 1", nodes: ["a"], seen: NOW - 5 * MIN, usage: {} }
  assert.deepEqual(keys(world({ units: [edge("a", "eu"), edge("b", "eu")], sources: { nodes: [NOW, { machines: [machine] }] } })), ["today silent:m"])
  assert.deepEqual(keys(world({ units: [edge("a", "eu", { state: "major" }), edge("b", "eu")], sources: { nodes: [NOW, { machines: [machine] }] } })), ["today node:edge:a"]) // said once
  assert.deepEqual(keys(world({ sources: { "device:box": [NOW - 4 * MIN, {}], github: [NOW - 31 * 3_600_000, {}], errors: [NOW - 21 * MIN, {}] } })), ["today silent:device:box", "today silent:github", "today silent:errors"])
})

test("disks: 80 is for the morning, 90 on the database is urgent, and it is over five points lower", () => {
  const at = (id: string, p: number, open?: Level) => keys(world({ sources: { [id]: host({ disks: { "/": p } }) }, open: new Map(open ? [[`disk:${id}:/`, open]] : []) }))
  assert.deepEqual([at("db", 79), at("db", 80), at("db", 90), at("server", 95)], [[], ["today disk:db:/"], ["now disk:db:/"], ["today disk:server:/"]])
  assert.deepEqual([at("db", 86, "now"), at("db", 84, "now"), at("db", 76, "today"), at("db", 74, "today")], [["now disk:db:/"], ["today disk:db:/"], ["today disk:db:/"], []])
  const w = world({ sources: { db: host({ disks: { "/": 82 } }) }, disks: { "db:/": { "2026-12-20": 76, "2026-12-21": 78, "2026-12-23": 82 } } })
  assert.deepEqual([findings(w)[0].title, findings(w)[0].detail], ["Database disk is 82% full", "Machine. Full in about 9 days."])
  assert.deepEqual([daysLeft({ "2026-12-22": 1, "2026-12-23": 9 }, 9), daysLeft({ "2026-12-20": 50, "2026-12-21": 50, "2026-12-23": 49 }, 49)], [null, null]) // too short to say, or not filling
})

test("backups are urgent, a stopped backup check is for the morning", () => {
  assert.deepEqual(keys(world({ sources: { db: host({}, { at: NOW, last: null, problems: { backup_fresh: "no backup", backup_archiver: "failing" } }) } })), ["now backup:backup_fresh", "now backup:backup_archiver"])
  assert.deepEqual(keys(world({ sources: { db: host({}, { at: NOW - 21 * MIN, last: NOW, problems: {} }) } })), ["today silent:backup"])
})

test("GitHub, errors, deploys, probe lines, refused reporters and the server's own queues", () => {
  const issue = (over = {}) => ({ title: "TypeError", url: "", first: NOW, last: NOW, counts: [0, 0, 1, NOW], opened: NOW, ...over })
  assert.deepEqual(keys(world({ sources: {
    github: [NOW, { runs: { "1": { ok: false, name: "Test", at: NOW, url: "" }, "2": { ok: true, name: "Nightly", at: NOW, url: "" } }, issues: { "7": { title: "Broken", url: "", at: NOW } } }],
    errors: [NOW, { issues: { "1": issue({ often: true }), "2": issue(), "3": issue({ back: NOW }), "4": issue({ opened: undefined }), "5": issue({ last: NOW - 25 * 3_600_000 }) } }],
    deploy: [NOW, { result: "rolled_back", what: "server 2" }], "probe:box": [NOW, { exec: { text: "timeout", at: NOW - 60 * MIN } }],
    refused: [NOW, { db: { why: "bad signature", at: NOW }, zz: { why: "unknown name", at: NOW }, old: { why: "x", at: NOW - 16 * MIN } }],
    nodes: [NOW, { machines: [], counts: { stuck_operations: 1, unsent_mail: 0, other: 5 } }],
  } })), ["later count:stuck_operations", "today probe:box:exec", "today tests", "later issue:7", "today error:1", "later error:2", "later error:3", "today deploy", "later refused:db", "later refused:zz"])
})

test("a finding is shown once it has lasted; what goes away before that never was a problem; a quiet source keeps its problems", () => {
  const w = world({ sources: { db: host({ disks: { "/": 95 } }) } })
  let step = advance([], findings(w), w)
  assert.deepEqual([step.insert.length, step.insert[0].shown], [1, 0])
  const waiting = problem({ key: "disk:db:/", source: "db", shown: 0, since: NOW - 2 * MIN })
  assert.equal(advance([waiting], findings(w), w).update[0].shown, 0)
  assert.equal(advance([{ ...waiting, since: NOW - 3 * MIN }], findings(w), w).update[0].shown, 1)
  const calm = world({ sources: { db: host({ disks: { "/": 10 } }) } }), quiet = world({ sources: { db: [NOW - 9 * MIN, {}] } })
  step = advance([waiting, { ...waiting, seq: 2, key: "x", shown: 1 }], [], calm)
  assert.deepEqual([step.drop.length, step.end.map((p) => p.seq)], [1, [2]])
  assert.deepEqual([advance([waiting], [], quiet).drop.length, advance([{ ...waiting, shown: 1 }], [], quiet).end.length], [0, 0])
  const nodes = (seen: number) => world({ sources: { nodes: [NOW, { machines: [{ id: "m", name: "M", nodes: [], seen, usage: {} }] }] } })
  const disk = problem({ key: "disk:m:/", source: "machine:m" })
  assert.deepEqual([advance([disk], [], nodes(NOW)).end.length, advance([disk], [], nodes(NOW - 9 * MIN)).end.length, advance([disk], [], world({ sources: { nodes: [NOW, { machines: [] }] } })).end.length], [1, 0, 1]) // a removed machine takes its problems along
})

test("mail: things that start together are one mail, at most one in ten minutes, never twice, never when muted", () => {
  const p = (over: Partial<Problem>) => problem({ since: NOW - 2 * MIN, ...over })
  assert.equal(dueNow([p({})], 0, NOW).length, 1)
  assert.equal(dueNow([p({ since: NOW - 30_000 })], 0, NOW).length, 0) // wait a minute for the rest
  assert.equal(dueNow([p({}), p({ seq: 2, shown: 0, since: NOW - 2 * MIN })], 0, NOW).length, 0) // another one is about to be shown
  assert.equal(dueNow([p({ since: NOW - 3 * MIN }), p({ seq: 2, shown: 0, since: NOW })], 0, NOW).length, 1) // but never longer than three
  assert.equal(dueNow([p({})], NOW - MAIL_GAP + 1, NOW).length, 0)
  for (const over of [{ mailed: 2 }, { muted: 1 }, { level: "today" as const }, { shown: 0 }]) assert.equal(dueNow([p(over)], 0, NOW).length, 0)
  assert.equal(dueNow([p({ mailed: 1 })], 0, NOW).length, 1) // it was in a morning mail and got worse
  assert.equal(dueMorning([p({ mailed: 2 }), p({ level: "later" })]).length, 0) // nothing new for the morning
  assert.equal(dueMorning([p({ level: "today", mailed: 1 })]).length, 0)
  assert.deepEqual(dueMorning([p({ mailed: 2 }), p({ seq: 2, level: "today" }), p({ seq: 3, level: "later" })]).map((x) => x.seq), [1, 2])
  assert.deepEqual([morningOf(Date.UTC(2026, 11, 23, 2, 29)), morningOf(Date.UTC(2026, 11, 23, 2, 30))], ["2026-12-22", "2026-12-23"]) // 08:00 in India
})

test("a region that runs out of public port numbers is in the morning mail from 70%, mailed at once from 90%, and each step is over 5 points lower", () => {
  const at = (n: number, open: [string, "today" | "now"][] = []) => findings(world({ units: [edge("e1", "eu")], open: new Map(open), sources: { nodes: [NOW, { machines: [], counts: { "ports:eu": n } }] } })).map((f) => `${f.level} ${f.title}`)
  assert.deepEqual([at(69), at(70)], [[], ["today EU has 70% of its public port numbers in use"]])
  const level = (n: number, open: "today" | "now") => at(n, [["count:ports:eu", open]]).map((f) => f.split(" ")[0]).join()
  assert.deepEqual([level(65, "today"), level(64, "today")], ["today", ""])
  assert.deepEqual([level(89, "today"), level(90, "today"), level(85, "now"), level(84, "now")], ["today", "now", "now", "today"])
})

test("errors: what is there at first is not new; later ones are; ten in the last hour is often; a solved one that shows up again came back", () => {
  const e = (id: string, count: number, first = NOW, last = NOW) => ({ id, title: `E${id}`, count: String(count), firstSeen: new Date(first).toISOString(), lastSeen: new Date(last).toISOString() })
  let s: ErrorsState = nextErrors(null, [e("1", 500, NOW - 9e8)], [e("9", 3, NOW - 9e8)], NOW, "https://errors.example.test")
  assert.equal(s.issues!["1"].opened, undefined)
  const t = NOW + 5 * MIN
  s = nextErrors(s, [e("1", 505, NOW - 9e8, t), e("2", 1, t, t), e("9", 4, NOW - 9e8, t), e("5", 1, t, t - 2 * 86_400_000)], [], t, "https://errors.example.test")
  assert.deepEqual(Object.entries(s.issues!).map(([k, i]) => [k, i.opened === undefined, i.back !== undefined, i.often]), [["1", true, false, false], ["2", false, false, false], ["9", false, true, false]])
  s = nextErrors(s, [e("1", 510, NOW - 9e8, t), e("2", 11, NOW, t)], [], t + 5 * MIN, "https://errors.example.test")
  assert.deepEqual([s.issues!["1"].often, s.issues!["2"].often], [true, true]) // an old one that suddenly rises is a problem too
  for (const later of [40, 80]) s = nextErrors(s, [e("2", 11, NOW, t)], [], t + later * MIN, "https://errors.example.test")
  assert.equal(s.issues!["2"].often, false) // it stopped
})

test("only well-formed numbers and short names are kept from a report", () => {
  assert.deepEqual(parseUsage({ cpu: 12.4, memory: 900, files: "x", disks: { "/": 81.6, "../x": 5, "/data": -1 }, extra: 1 }), { cpu: 12, memory: undefined, files: undefined, disks: { "/": 82 } })
  assert.deepEqual(parseUsage(null), { cpu: undefined, memory: undefined, files: undefined, disks: {} })
  const s = parseSummary({ data: { machines: [{ id: "a", name: "A\nB", age_seconds: 30, nodes: ["n", 5], usage: {} }, { id: "b", name: "", age_seconds: 1 }, { id: "c", name: "C" }, null], counts: { ok: 2, "BAD": 1, neg: -1, "ports:eu-1": 66, "ports:<b>": 80 } } }, NOW)
  assert.deepEqual([s.machines.map((m) => [m.id, m.name, m.nodes, m.seen]), s.counts], [[["a", "A B", ["n"], NOW - 30_000]], { ok: 2, "ports:eu-1": 66 }])
})

// The same file a Paperboat server runs against its own rules (server/internal/problems/rules_test.go).
const shared = JSON.parse(readFileSync(new URL("../../shared/testdata/problem-rules.json", import.meta.url), "utf8"))
const bare = (ref: string) => ref.slice(ref.indexOf(":") + 1)
const ago = (seconds: number) => NOW - seconds * 1000

function sharedWorld(c: any): World {
  const hosts = (c.machines ?? []).filter((m: any) => m.id in HOSTS), others = (c.machines ?? []).filter((m: any) => !(m.id in HOSTS))
  const sources: Record<string, [number, unknown]> = Object.fromEntries(hosts.map((m: any) => [m.id, [ago(m.age), { usage: m.usage ?? {}, backup: m.backup ? { at: ago(m.backup.age), last: NOW, problems: m.backup.problems } : null }]]))
  if (others.length || c.counts) sources.nodes = [NOW, { machines: others.map((m: any) => ({ id: m.id, name: m.name, nodes: (m.nodes ?? []).map(bare), seen: ago(m.age), usage: m.usage ?? {} })), counts: c.counts ?? {} }]
  const units = [
    ...(c.nodes ?? []).map((n: any) => unit(`${n.role}:${n.id}`, { name: n.id, component: `${n.role}s`, role: n.role, region: n.region, region_name: n.region_name, state: n.down ? "major" : "operational", since: ago(n.age) })),
    ...hosts.filter((m: any) => m.answers === false).map((m: any) => unit(`outside-${m.id}`, { component: HOSTS[m.id].outside, state: "major" })),
  ]
  return world({ units, sources, open: new Map(Object.entries(c.open ?? {}) as [string, Level][]), disks: c.disks ?? {} })
}

const sharedProblems = (list: any[]) => list.map((p, i) => problem({ seq: i, key: p.key ?? "k", source: p.machine in HOSTS ? p.machine : `machine:${p.machine}`, level: p.level ?? "now",
  since: ago(p.since_age ?? 0), shown: p.shown === false ? 0 : 1, mailed: p.mailed ?? 0, muted: p.muted ? 1 : 0 }))

test("the limits, rules and mail times are a server's", () => {
  assert.deepEqual(Object.keys(RULES).sort(), [...Object.keys(shared.rules), ...shared.worker_only].sort())
  for (const [name, [level, after]] of Object.entries(shared.rules as Record<string, [Level, number]>)) assert.deepEqual(RULES[name as keyof typeof RULES], { level, after: after * 1000 }, name)
  assert.deepEqual([LINES, MARGIN], [shared.lines, shared.margin])
  assert.deepEqual([SILENT.machine, SILENT.backup, MAIL_GAP, SETTLE, GROUP_WAIT, MORNING_UTC].map((ms) => ms / 1000),
    ["silent_machine", "silent_backup", "mail_gap", "settle", "group_wait", "morning_utc"].map((k) => shared.seconds[k]))
})

test("findings shared with a server", () => {
  for (const c of shared.findings) {
    // the Worker's own outside checks of the site are not a server's
    const found = findings(sharedWorld(c)).filter((f) => !/^(site|slow):/.test(f.key))
    assert.deepEqual(found.map((f) => `${f.level} ${f.key}: ${f.title}`).sort(), [...c.expect].sort(), c.name)
    for (const [key, detail] of Object.entries(c.details ?? {})) assert.equal(found.find((f) => f.key === key)!.detail, detail, c.name)
  }
})

test("a problem's life and its mails, shared with a server", () => {
  for (const [days, percent, left] of shared.days_left) assert.equal(daysLeft(days, percent), left)
  for (const c of shared.advance) {
    const w = sharedWorld(c), step = advance(sharedProblems(c.open), findings(w), w)
    for (const kind of ["insert", "update", "end", "drop"] as const)
      assert.deepEqual(step[kind].map((p) => `${p.key} ${p.shown ? "shown" : "waiting"}`), c.expect[kind] ?? [], `${c.name}: ${kind}`)
  }
  for (const c of shared.due_now) assert.deepEqual(dueNow(sharedProblems(c.problems), c.last_mail_age === undefined ? 0 : ago(c.last_mail_age), NOW).map((p) => p.seq), c.expect, c.name)
  for (const c of shared.due_morning) assert.deepEqual(dueMorning(sharedProblems(c.problems)).map((p) => p.seq), c.expect, c.name)
  for (const [at, morning] of shared.morning_of) assert.equal(morningOf(Date.parse(at)), morning)
})
