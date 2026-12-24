import { test } from "node:test"
import assert from "node:assert/strict"
import { nextErrors } from "../lib/hub.ts"
import { parseQuiet } from "../lib/nodes.ts"
import { advance, dueMorning, dueNow, findings, MAIL_GAP, morningOf, type ErrorsState, type Problem, type Unit, type World } from "../lib/problems.ts"

const NOW = Date.UTC(2026, 11, 23, 12), MIN = 60_000
const unit = (id: string, over: Partial<Unit> = {}): Unit => ({ id, name: id, state: "operational", since: NOW - 9 * MIN, component: "api", component_name: "Sign-in & API", ...over })
const edge = (id: string, region: string, over: Partial<Unit> = {}) => unit(`edge:${id}`, { name: id, component: "edges", component_name: "Tunnels", role: "edge", region, region_name: region.toUpperCase(), ...over })
const world = (over: Partial<Omit<World, "sources">> & { sources?: Record<string, [number, unknown]> } = {}): World =>
  ({ now: NOW, outside: true, units: [unit("api_health")], open: new Set(), ...over, sources: new Map(Object.entries(over.sources ?? {}).map(([k, [seen, state]]) => [k, { seen, state }])) })
const keys = (w: World) => findings(w).map((f) => `${f.level} ${f.key}`)
const problem = (over: Partial<Problem> = {}): Problem => ({ seq: 1, key: "k", source: "site", title: "t", detail: "d", link: "", level: "now", since: NOW - 5 * MIN, ended: null, mailed: 0, muted: 0, ...over })

test("nothing wrong is an empty list", () => {
  assert.deepEqual(findings(world({ sources: { nodes: [NOW, {}], github: [NOW, {}], errors: [NOW, {}], deploy: [NOW - 9e9, { result: "kept" }] } })), [])
})

test("a site that is down is urgent and stays one problem until it is green; slow is only listed", () => {
  assert.deepEqual(keys(world({ units: [unit("api_health", { state: "major" }), unit("api_read")] })), ["now site:api"])
  const open = new Set(["site:api"])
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

test("silence: the node list, a probe device, GitHub and the error tracker each say when they stopped", () => {
  const late: [number, unknown] = [NOW - 4 * MIN, {}]
  assert.deepEqual(keys(world({ sources: { nodes: late } })), ["today silent:nodes"])
  assert.deepEqual(keys(world({ units: [unit("api_health", { state: "major" })], sources: { nodes: late } })), ["now site:api"]) // the site being down says it
  assert.deepEqual(keys(world({ sources: { "device:box": [NOW - 4 * MIN, {}], github: [NOW - 31 * 3_600_000, {}], errors: [NOW - 21 * MIN, {}] } })), ["today silent:device:box", "today silent:github", "today silent:errors"])
})

test("GitHub, errors, deploys, probe lines and refused reporters", () => {
  const issue = (over = {}) => ({ title: "TypeError", url: "", first: NOW, last: NOW, counts: [0, 0, 1, NOW], opened: NOW, ...over })
  assert.deepEqual(keys(world({ sources: {
    github: [NOW, { runs: { "1": { ok: false, name: "Test", at: NOW, url: "" }, "2": { ok: true, name: "Nightly", at: NOW, url: "" } }, issues: { "7": { title: "Broken", url: "", at: NOW } } }],
    errors: [NOW, { issues: { "1": issue({ often: true }), "2": issue(), "3": issue({ back: NOW }), "4": issue({ opened: undefined }), "5": issue({ last: NOW - 25 * 3_600_000 }) } }],
    deploy: [NOW, { result: "rolled_back", what: "server 2" }], "probe:box": [NOW, { exec: { text: "timeout", at: NOW - 60 * MIN } }],
    refused: [NOW, { deploy: { why: "bad signature", at: NOW }, zz: { why: "unknown name", at: NOW }, old: { why: "x", at: NOW - 16 * MIN } }],
  } })), ["today probe:box:exec", "today tests", "later issue:7", "today error:1", "later error:2", "later error:3", "today deploy", "later refused:deploy", "later refused:zz"])
})

test("a problem is kept while it is found and ends when it is not; an error tracker that is away keeps its errors", () => {
  const w = world({ units: [unit("api_health", { state: "major", since: NOW - 2 * MIN })] })
  let step = advance([], findings(w), w)
  assert.deepEqual([step.insert.map((p) => [p.key, p.since]), step.update, step.end], [[["site:api", NOW - 2 * MIN]], [], []])
  step = advance([problem({ key: "site:api" })], findings(w), w)
  assert.deepEqual([step.insert.length, step.update.map((p) => p.title), step.end.length], [0, ["Sign-in & API is down"], 0])
  const error = problem({ key: "error:1", source: "errors" })
  const tracker = (seen: number) => world({ sources: { errors: [seen, {}] } })
  assert.deepEqual([advance([error], [], tracker(NOW)).end.length, advance([error], [], tracker(NOW - 21 * MIN)).end.length, advance([problem({ key: "k" })], [], world()).end.length], [1, 0, 1])
})

test("mail: things that start together are one mail, at most one in ten minutes, never twice, never when muted", () => {
  const p = (over: Partial<Problem>) => problem({ since: NOW - 2 * MIN, ...over })
  assert.equal(dueNow([p({})], 0, NOW).length, 1)
  assert.equal(dueNow([p({ since: NOW - 30_000 })], 0, NOW).length, 0) // wait a minute for the rest
  assert.equal(dueNow([p({}), p({ seq: 2, since: NOW })], 0, NOW).length, 0) // another one just started
  assert.equal(dueNow([p({ since: NOW - 3 * MIN }), p({ seq: 2, since: NOW })], 0, NOW).length, 2) // but never longer than three
  assert.equal(dueNow([p({})], NOW - MAIL_GAP + 1, NOW).length, 0)
  for (const over of [{ mailed: 2 }, { muted: 1 }, { level: "today" as const }]) assert.equal(dueNow([p(over)], 0, NOW).length, 0)
  assert.equal(dueNow([p({ mailed: 1 })], 0, NOW).length, 1) // it was in a morning mail and got worse
  assert.equal(dueMorning([p({ mailed: 2 }), p({ level: "later" })]).length, 0) // nothing new for the morning
  assert.equal(dueMorning([p({ level: "today", mailed: 1 })]).length, 0)
  assert.deepEqual(dueMorning([p({ mailed: 2 }), p({ seq: 2, level: "today" }), p({ seq: 3, level: "later" })]).map((x) => x.seq), [1, 2])
  assert.deepEqual([morningOf(Date.UTC(2026, 11, 23, 2, 29)), morningOf(Date.UTC(2026, 11, 23, 2, 30))], ["2026-12-22", "2026-12-23"]) // 08:00 in India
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

test("only short node names are kept from the server's list of quiet nodes", () => {
  assert.deepEqual([...parseQuiet({ data: { quiet: ["a", 5, "", "x".repeat(129), "b"] } })], ["a", "b"])
  assert.equal(parseQuiet({ data: {} }).size + parseQuiet(null).size, 0)
})
