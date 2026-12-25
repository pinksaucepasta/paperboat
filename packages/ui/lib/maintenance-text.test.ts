import { expect, test } from "bun:test"
import { expectedBack } from "./maintenance-text"

// The cases of shared/maintenance/maintenance_test.go.
const now = Date.parse("2026-12-24T06:30:00Z") // 12:00 in Kolkata
const zone = "Asia/Kolkata"

test("the expected end reads as in Go, and only while it lies ahead", () => {
  expect(expectedBack(undefined, now, zone)).toBeUndefined()
  expect(expectedBack("soon", now, zone)).toBeUndefined()
  expect(expectedBack("2026-12-24T09:00:00Z", now, zone)).toBe("We expect to be back around 14:30.")
  expect(expectedBack("2026-12-24T09:00:00Z", now, "UTC")).toBe("We expect to be back around 09:00 UTC.")
  expect(expectedBack("2026-12-25T09:00:00Z", now, zone)).toBe("We expect to be back around 14:30 on 25 December.")
  expect(expectedBack("2027-12-24T09:00:00Z", now, zone)).toBe("We expect to be back around 14:30 on 24 December.")
  expect(expectedBack("2026-12-24T06:29:00Z", now, zone)).toBeUndefined()
})
