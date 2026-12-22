import { expect, test } from "bun:test"
import { codeInUse } from "@/lib/terminal/invite"
import type { CodeAccess } from "@/lib/terminal/queries"

const access = (enabled: boolean, guests: string[]): CodeAccess => ({
  terminal_session_id: "s",
  enabled,
  generation: 2,
  role: "viewer",
  guests: guests.map((name) => ({ id: name, display_name: name, expires_at: "2026-01-01T00:00:00Z" })),
})

test("an expired code is still in use while someone it let in is connected, so Stop sharing ends them", () => {
  expect(codeInUse(access(true, []))).toBe(true)
  expect(codeInUse(access(false, ["Ana"]))).toBe(true)
  expect(codeInUse(access(false, []))).toBe(false)
  expect(codeInUse(undefined)).toBe(false)
})
