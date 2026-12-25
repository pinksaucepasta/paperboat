import { expect, test } from "bun:test"
import { narrowed, sendToEach, tagsOf } from "@/lib/send-many"
import { hashOnce } from "@/lib/terminal/file-paste"

const machines = [
  { id: "mach_1", label: "ci-1", tags: ["tag:ci"] },
  { id: "mach_2", label: "both", tags: ["tag:web", "tag:ci"] },
  { id: "mach_3", label: "web-1", tags: ["tag:web"] },
  { id: "mach_4", label: "Laptop" },
]
const names = (tags: string[], search = "") => narrowed(machines, tags, search).map((entry) => entry.label)

test("tags and the search narrow the list together: a second tag leaves the machines with both", () => {
  expect(names([])).toEqual(["ci-1", "both", "web-1", "Laptop"])
  expect(names(["tag:ci"])).toEqual(["ci-1", "both"])
  expect(names(["tag:ci", "tag:web"])).toEqual(["both"])
  expect(names(["tag:ci"], " CI")).toEqual(["ci-1"])
  expect(names([], "lap")).toEqual(["Laptop"])
  expect(names([], "mach_3")).toEqual(["web-1"])
  expect(tagsOf(machines)).toEqual(["tag:ci", "tag:web"])
})

test("a few machines are sent to at a time, one at a time through the same machine, and all of them in the end", async () => {
  let running = 0
  let most = 0
  const through: Record<string, number> = {}
  const done: string[] = []
  const items = [...Array.from({ length: 9 }, (_, at) => `m${at}`), "holder", "holder", "holder"]
  await sendToEach(
    items,
    (item) => item,
    async (item, index) => {
      most = Math.max(most, ++running)
      through[item] = (through[item] ?? 0) + 1
      expect(through[item]).toBe(1)
      await new Promise((resolve) => setTimeout(resolve, 2))
      through[item]--
      running--
      done.push(`${item} ${index}`)
    },
  )
  expect(most).toBe(4)
  expect(new Set(done).size).toBe(items.length)
  await sendToEach([], String, async () => undefined)
})

test("a file is hashed once for all machines, and again after a failure", async () => {
  let calls = 0
  const file = new File(["x"], "x")
  const answers = [{ error: "hash_failed", message: "" }, { sha256: "0".repeat(64) }]
  const api = { hashFile: async () => answers[calls++] }
  await hashOnce(api, file)
  const [first, second] = await Promise.all([hashOnce(api, file), hashOnce(api, file)])
  expect(first).toEqual({ sha256: "0".repeat(64) })
  expect(second).toBe(first)
  expect(calls).toBe(2)
})
