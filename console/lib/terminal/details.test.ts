import { expect, test } from "bun:test"
import { detailsOf, lookNumber, lookOf, readTerminalDetails, terminalLabel, type Told } from "@/lib/terminal/details"

const grant = (machine_id: string, session_ids: string[]) => ({
  machine_id,
  session_ids,
  credential: `signed ${machine_id}`,
  expires_at: "2026-12-22T00:00:00Z",
  environment_id: "e",
  machine_generation: 1,
  access_session_id: "a",
})

test("each machine's answer is passed on as it comes; a silent machine's terminals and unasked ones are not", async () => {
  const heard: Told[] = []
  const asked: unknown[] = []
  let slow = () => {}
  const reading = readTerminalDetails(["t1", "t2", "t3"], "personal", (told) => heard.push(told), {
    grants: async () => [grant("m1", ["t1"]), grant("m2", ["t2"]), grant("m3", ["t3"])],
    request: async (machine, _, payload) => {
      asked.push(payload)
      if (machine === "m2") throw new Error("gone")
      if (machine === "m3") await new Promise<void>((resolve) => (slow = resolve))
      const session_id = machine === "m1" ? "t1" : "t3"
      return {
        sessions: [
          { session_id, title: `on ${machine}`, participants: [] },
          { session_id: "not_asked", title: "x" },
        ],
      } as never
    },
  })
  await new Promise((resolve) => setTimeout(resolve, 5))
  expect(heard).toEqual([{ t1: { title: "on m1", folder: "", foreground_process: "", participants: [] } }])
  slow()
  await reading
  expect(heard.slice(1).map((told) => Object.keys(told))).toEqual([["t3"], ["t2"]])
  expect(heard[2]).toEqual({ t2: null })
  expect(asked[0]).toEqual({ action: "terminal-details", session_ids: ["t1"], grant: "signed m1" })
})

test("a refused question leaves every row without details instead of loading forever", async () => {
  const heard: Told[] = []
  const refused = readTerminalDetails(["t1"], "personal", (told) => heard.push(told), {
    grants: async () => Promise.reject(new Error("refused")),
    request: async () => Promise.reject(new Error("never asked")),
  })
  await expect(refused).rejects.toThrow("refused")
  expect(heard).toEqual([{ t1: null }])
})

test("a program cannot reorder or flood a row with its title", () => {
  expect(detailsOf({ current_directory: "/srv", started_in: "/home" }).folder).toBe("/srv")
  expect(detailsOf({ started_in: "/home" }).folder).toBe("/home")
  const { title, participants } = detailsOf({ title: "a\u202eb\u0007c" + "x".repeat(500), participants: null })
  expect(title).toBe("abc" + "x".repeat(125))
  expect(participants).toBeUndefined()
})

test("a terminal is called what it shows, unless a person named it", () => {
  const shows = { title: "Claude Code", folder: "C:\\work\\api\\", foreground_process: "claude" }
  expect(terminalLabel({ name: "deploy", named: true }, shows)).toBe("deploy")
  expect(terminalLabel({ name: "calm-amber-harbor" }, shows)).toBe("Claude Code")
  expect(terminalLabel({ name: "calm-amber-harbor" }, { ...shows, title: "" })).toBe("claude · api")
  expect(terminalLabel({ name: "calm-amber-harbor" }, { title: "", folder: "/", foreground_process: "zsh" })).toBe(
    "zsh · /",
  )
  expect(terminalLabel({ name: "calm-amber-harbor" }, null)).toBe("calm-amber-harbor")
})

test("what a program says about its work is one of four words, and its message clean text", () => {
  expect(detailsOf({ status: { state: "needs_you", message: "Run\u202e it?\u0007" } }).status).toEqual({
    state: "needs_you",
    message: "Run it?",
  })
  expect(detailsOf({ status: { state: "done" } }).status).toEqual({ state: "done", message: "" })
  for (const status of [undefined, null, "done", { state: "toString" }, { state: 1 }])
    expect(detailsOf({ status })).not.toHaveProperty("status")
})

test("how a tab looked is one number and comes back from it", () => {
  for (const look of [
    { width: 71, state: undefined, word: false },
    { width: 120, state: "working", word: true },
    { width: 9, state: "failed", word: true },
    { width: 180, state: "working", word: false },
    { width: 180, state: "failed", word: false },
  ] as const)
    expect(lookOf(lookNumber(look))).toEqual(look)
  expect(lookOf(0)).toBeUndefined()
})
