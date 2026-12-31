import { expect, test } from "bun:test"
import { codeInUse, guestsStillIn, withGuestsStillIn } from "@/lib/terminal/invite"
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

test("after its expiry a code's guests are the ones the machine still has", () => {
  const names = (value: CodeAccess) => value.guests.map((guest) => guest.id)
  expect(names(withGuestsStillIn(access(false, ["Ana", "Ben"]), [{ account_id: "Ben" }]))).toEqual(["Ben"])
  expect(names(withGuestsStillIn(access(false, ["Ana"]), undefined))).toEqual(["Ana"])
  expect(names(withGuestsStillIn(access(true, ["Ana"]), []))).toEqual(["Ana"])
})

test("while a code is open only the guests who are there count as joined", () => {
  const joined = (attached?: string[]) =>
    guestsStillIn(
      access(true, ["Ana", "Ben"]),
      attached?.map((id) => ({ account_id: id })),
    ).map((guest) => guest.id)
  expect(joined(["Ben", "owner"])).toEqual(["Ben"])
  expect(joined([])).toEqual([])
  expect(joined()).toEqual(["Ana", "Ben"])
})
