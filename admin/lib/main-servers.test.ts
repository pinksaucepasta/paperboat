import { expect, test } from "bun:test"
import { fullestDisk } from "./main-servers"

test("a machine shows its fullest disk", () => {
  expect(
    fullestDisk([
      { path: "/", used_bytes: 41, bytes: 100 },
      { path: "/var", used_bytes: 63, bytes: 100 },
    ]),
  ).toBe("63%")
  expect(fullestDisk([{ path: "/", used_bytes: 0, bytes: 0 }])).toBe("Unknown")
  expect(fullestDisk([])).toBe("Unknown")
})
