import { expect, test } from "bun:test"
import { accessBox, accessChange, memberNames, type Team } from "@/lib/teams"

test("members are their names; the e-mail stands in for a missing name and tells apart two who share one", () => {
  const members = [
    { account_id: "a", display_name: "Ann", email: "a@example.test" },
    { account_id: "b", display_name: "Bo", email: "b@example.test" },
    { account_id: "c", display_name: "Bo", email: "c@example.test" },
    { account_id: "d", display_name: "", email: "d@example.test" },
    { account_id: "e" },
  ]
  expect([...memberNames({ members } as unknown as Team).values()]).toEqual([
    "Ann",
    "Bo (b@example.test)",
    "Bo (c@example.test)",
    "d@example.test",
    "e",
  ])
})

test("an access box is ticked for all, mixed for some and fixed by the policy; only what was touched is sent", () => {
  const ana = { granted: ["terminal" as const], policy: ["exec" as const] }
  const ben = { granted: [], policy: ["exec" as const, "files" as const] }
  expect(accessBox([ana, ben], "exec", undefined)).toEqual({ byPolicy: 2, fixed: true, checked: true, mixed: false })
  expect(accessBox([ana, ben], "terminal", undefined)).toEqual({
    byPolicy: 0,
    fixed: false,
    checked: false,
    mixed: true,
  })
  expect(accessBox([ana, ben], "files", undefined)).toMatchObject({ byPolicy: 1, fixed: false, mixed: true })
  expect(accessBox([ana, ben], "terminal", true)).toMatchObject({ checked: true, mixed: false })
  expect(accessChange([ana, ben], {})).toEqual({ add: [], remove: [] })
  expect(accessChange([ana, ben], { files: true, exec: false, terminal: false })).toEqual({
    add: ["files"],
    remove: ["terminal"],
  })
  // A box the policy fixes cannot be cleared.
  expect(accessChange([{ granted: ["exec"], policy: ["exec"] }], { exec: false })).toEqual({ add: [], remove: [] })
  // Everybody chosen has it already, or nobody has it by hand: nothing to change.
  expect(accessChange([ana], { terminal: true, files: false })).toEqual({ add: [], remove: [] })
})
