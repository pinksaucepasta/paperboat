import { expect, test } from "bun:test"
import { firstFrames, sourceFrames, trackerSaid } from "@/lib/tracker"

const stack = (ours: number[], length: number) =>
  Array.from({ length }, (_, i) => ({ in_app: ours.includes(i), at: i }))

test("a stack opens at its first frames of our own code", () => {
  expect(firstFrames(stack([0, 1, 2, 3, 4, 5, 6], 20))).toHaveLength(5)
  expect(firstFrames(stack([2, 3, 4, 8, 9, 12], 20))).toHaveLength(10)
  expect(firstFrames(stack([10, 11], 20))).toHaveLength(12)
  expect(firstFrames(stack([0], 20))).toHaveLength(5)
  expect(firstFrames(stack([], 3))).toHaveLength(3)
})

test("what a record or an event does not have is not there", () => {
  expect(sourceFrames(undefined, 1, "open")).toEqual([])
  expect(sourceFrames("a.go", "7", "open")).toEqual([{ file: "a.go", line: 7, function: "open", in_app: true }])
  expect(trackerSaid({ title: "TypeError: x", type: "TypeError", value: "x", tags: {} })).toBe("")
  expect(trackerSaid({ title: "short", type: "TypeError", value: "x", tags: {} })).toBe("TypeError: x")
  expect(trackerSaid({ title: "t", type: "e", tags: { error_message: "dial failed" } })).toBe("dial failed")
})
