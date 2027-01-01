import { expect, test } from "bun:test"
import { accessBox, accessChange, memberNames, whichPeople, type Team } from "@/lib/teams"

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
  expect(memberNames({ members } as unknown as Team, "d").get("d")).toBe("You")
})

test("an access box is ticked for all, mixed for some and fixed by the policy; only what was touched is sent", () => {
  const ana = { granted: ["terminal" as const], policy: ["exec" as const], blocked: [], always: [] }
  const ben = { granted: [], policy: ["exec" as const, "files" as const], blocked: [], always: [] }
  expect(accessBox([ana, ben], "exec", undefined)).toEqual({
    byPolicy: [ana, ben],
    always: [],
    blocked: [],
    fixed: true,
    checked: true,
    mixed: false,
  })
  expect(accessBox([ana, ben], "terminal", undefined)).toEqual({
    byPolicy: [],
    always: [],
    blocked: [],
    fixed: false,
    checked: false,
    mixed: true,
  })
  expect(accessBox([ana, ben], "files", undefined)).toMatchObject({ byPolicy: [ben], fixed: false, mixed: true })
  expect(accessBox([ana, ben], "terminal", true)).toMatchObject({ checked: true, mixed: false })
  // What a deny takes is not ticked although it was given by hand, and ticking cannot change it.
  const denied = { granted: ["files" as const], policy: [], blocked: ["files" as const], always: [] }
  expect(accessBox([denied], "files", undefined)).toMatchObject({
    blocked: [denied],
    fixed: true,
    checked: false,
    mixed: false,
  })
  expect(accessChange([ana, ben], {})).toEqual({ add: [], remove: [] })
  expect(accessChange([ana, ben], { files: true, exec: false, terminal: false })).toEqual({
    add: ["files"],
    remove: ["terminal"],
  })
  // A box the policy fixes cannot be cleared.
  expect(accessChange([{ granted: ["exec"], policy: ["exec"], blocked: [], always: [] }], { exec: false })).toEqual({
    add: [],
    remove: [],
  })
  // Everybody chosen has it already, or nobody has it by hand: nothing to change.
  expect(accessChange([ana], { terminal: true, files: false })).toEqual({ add: [], remove: [] })
})

test("a click on a box that is not fixed always changes something, whoever a deny keeps from the action", () => {
  const id = "exec" as const
  const kinds = [
    { granted: [], policy: [], blocked: [], always: [] },
    { granted: [id], policy: [], blocked: [], always: [] },
    { granted: [], policy: [id], blocked: [], always: [] },
    { granted: [id], policy: [id], blocked: [], always: [] },
    { granted: [], policy: [], blocked: [id], always: [] },
    { granted: [id], policy: [], blocked: [id], always: [] },
    { granted: [], policy: [], blocked: [], always: [id] },
  ]
  for (const a of kinds)
    for (const b of kinds) {
      const box = accessBox([a, b], id, undefined)
      if (box.fixed) continue
      const on = !box.checked // what the checkbox reports: a mixed one is not checked
      const change = accessChange([a, b], { [id]: on })
      expect([a, b, change.add.length + change.remove.length]).toEqual([a, b, 1])
      expect(accessBox([a, b], id, on)).toMatchObject({ checked: on, mixed: false })
    }
  // Ana has it by hand and is blocked, Ben has it: the box is Ben's, and clearing it can be saved.
  expect(accessBox([kinds[5], kinds[1]], id, undefined)).toMatchObject({ checked: true, mixed: false, fixed: false })
  expect(accessChange([kinds[5], kinds[1]], { [id]: false })).toEqual({ add: [], remove: [id] })
  // The machine's owner has it whatever is ticked: fixed for them alone, still to choose for the other.
  expect(accessBox([kinds[6]], id, undefined)).toMatchObject({ always: [kinds[6]], checked: true, fixed: true })
  expect(accessBox([kinds[6], kinds[0]], id, undefined)).toMatchObject({ mixed: true, fixed: false })
  // The policy gives it to one and blocks the other: nothing is left to choose.
  expect(accessBox([kinds[2], kinds[4]], id, undefined)).toMatchObject({ checked: true, fixed: true })
})

test("a line about some of the chosen people names up to two of them, and counts more", () => {
  expect(whichPeople(["Ben"], 1)).toBe("")
  expect(whichPeople(["Ben"], 2)).toBe("Ben")
  expect(whichPeople(["Ben", "Chloe"], 5)).toBe("Ben and Chloe")
  expect(whichPeople(["Ben", "Chloe", "Eli"], 5)).toBe("3 of the 5 people you chose")
})
