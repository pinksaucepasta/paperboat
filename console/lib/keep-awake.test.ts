import { expect, test } from "bun:test"
import { keepAwakeNote } from "@/lib/keep-awake"

test("Keep awake waits for the machine, and after a while says that its service does not answer", () => {
  expect(keepAwakeNote("pending", "studio", false)).toBe("Waiting for studio")
  expect(keepAwakeNote("pending", "studio", true)).toBe("Its service doesn’t answer. Run pb doctor on it")
  expect(keepAwakeNote("applied", "studio", true)).toBeUndefined()
})
