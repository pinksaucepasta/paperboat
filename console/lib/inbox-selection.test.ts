import { expect, test } from "bun:test"
import type { InboxFile } from "@/lib/files"
import { isPartly, isTicked, prune, tick, untick, type Selection } from "@/lib/inbox-selection"

const file = (id: string): InboxFile => ({ id, name: id, size: 1, received_at: "2026-11-11T00:00:00Z" })
const folder = (id: string): InboxFile => ({ ...file(id), folder: true, size: 0 })
// project { src { deep { notes }, main }, readme }, report
const top = [folder("project"), file("report")]
const holds: Record<string, InboxFile[]> = {
  project: [folder("src"), file("readme")],
  src: [folder("deep"), file("main")],
  deep: [file("notes")],
}
const children = (id: string) => holds[id]
const entry = (id: string, ...above: string[]) => ({ file: holds[id] ? folder(id) : file(id), above })
const ids = (selection: Selection) => [...selection.keys()].sort()
const none: Selection = new Map()

test("a ticked folder stands for all it holds, so nothing goes twice", () => {
  const some = tick(tick(none, entry("main", "project", "src")), entry("report"))
  const all = tick(some, entry("project"))
  expect(ids(all)).toEqual(["project", "report"])
  expect(isTicked(all, entry("notes", "project", "src", "deep"))).toBe(true)
  expect(isPartly(all, entry("src", "project"))).toBe(false)
})

test("a folder with something selected inside is partly selected", () => {
  const one = tick(none, entry("main", "project", "src"))
  expect(isPartly(one, entry("project"))).toBe(true)
  expect(isPartly(one, entry("src", "project"))).toBe(true)
  expect(isPartly(one, entry("deep", "project", "src"))).toBe(false)
  expect(isTicked(one, entry("project"))).toBe(false)
})

test("unticking under a ticked folder selects its other content at each level down to there", () => {
  const rest = untick(tick(none, entry("project")), entry("notes", "project", "src", "deep"), children)
  expect(ids(rest)).toEqual(["main", "readme"])
  expect(rest.get("main")?.above).toEqual(["project", "src"])
  expect(isPartly(rest, entry("project"))).toBe(true)
  expect(isTicked(rest, entry("deep", "project", "src"))).toBe(false)

  const folderOut = untick(tick(none, entry("project")), entry("src", "project"), children)
  expect(ids(folderOut)).toEqual(["readme"])
})

test("unticking something selected on its own, or a folder, takes just that", () => {
  const two = tick(tick(none, entry("main", "project", "src")), entry("report"))
  expect(ids(untick(two, entry("report"), children))).toEqual(["main"])
  expect(ids(untick(tick(none, entry("project")), entry("project"), children))).toEqual([])
})

test("what a listing no longer has leaves the selection; what isn't listed now stays", () => {
  const picked = tick(tick(none, entry("notes", "project", "src", "deep")), entry("report"))
  expect(prune(picked, top, children)).toBe(picked)
  expect(prune(picked, top, () => undefined)).toBe(picked)
  expect(prune(picked, undefined, () => undefined)).toBe(picked)
  // Gone itself, and gone with a folder above it.
  expect(ids(prune(picked, [folder("project")], children))).toEqual(["notes"])
  expect(ids(prune(picked, top, (id) => (id === "project" ? [file("readme")] : children(id))))).toEqual(["report"])
})
