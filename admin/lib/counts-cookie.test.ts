import { expect, test } from "bun:test"
import { countsIn } from "@/lib/counts-cookie"

test("only whole counts are taken from the cookie", () => {
  expect(
    countsIn(JSON.stringify([["users", 3], ["x", -1], ["y", 1.5], ["z", "2 px"], ["r", "41.59"], [4, 4], null, "a"])),
  ).toEqual([
    ["users", 3],
    ["r", "41.59"],
  ])
  expect(countsIn("{}")).toEqual([])
  expect(countsIn("not json")).toEqual([])
  expect(countsIn(undefined)).toEqual([])
})
