import { expect, test } from "bun:test"
import { skyAt } from "@/lib/sky"

test("the sky turns at 5, 8, 17 and 20", () => {
  expect([0, 4, 5, 7, 8, 16, 17, 19, 20, 23].map(skyAt)).toEqual(["night", "night", "dawn", "dawn", "day", "day", "dusk", "dusk", "night", "night"])
})
