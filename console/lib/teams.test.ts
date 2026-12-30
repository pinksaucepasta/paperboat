import { expect, test } from "bun:test"
import { accessBox, accessChange, blockedPorts, memberNames, whichPeople, type Team } from "@/lib/teams"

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
  const ana = { granted: ["terminal" as const], policy: ["exec" as const], blocked: [] }
  const ben = { granted: [], policy: ["exec" as const, "files" as const], blocked: [] }
  expect(accessBox([ana, ben], "exec", undefined)).toEqual({
    byPolicy: [ana, ben],
    blocked: [],
    fixed: true,
    checked: true,
    mixed: false,
  })
  expect(accessBox([ana, ben], "terminal", undefined)).toEqual({
    byPolicy: [],
    blocked: [],
    fixed: false,
    checked: false,
    mixed: true,
  })
  expect(accessBox([ana, ben], "files", undefined)).toMatchObject({ byPolicy: [ben], fixed: false, mixed: true })
  expect(accessBox([ana, ben], "terminal", true)).toMatchObject({ checked: true, mixed: false })
  // What a deny takes is not ticked although it was given by hand, and ticking cannot change it.
  const denied = { granted: ["files" as const], policy: [], blocked: ["files" as const] }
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
  expect(accessChange([{ granted: ["exec"], policy: ["exec"], blocked: [] }], { exec: false })).toEqual({
    add: [],
    remove: [],
  })
  // Everybody chosen has it already, or nobody has it by hand: nothing to change.
  expect(accessChange([ana], { terminal: true, files: false })).toEqual({ add: [], remove: [] })
})

test("blocked ports are one line for the people they are the same for, each port once", () => {
  const same = (ports: string) => ports
  expect(blockedPorts([""], same)).toEqual([])
  expect(blockedPorts(["22,8000-8100", "22,8000-8100"], same)).toEqual([
    { text: "Ports 22, 8000-8100", people: ["22,8000-8100", "22,8000-8100"] },
  ])
  expect(blockedPorts(["25,3306-3307", "25", ""], same)).toEqual([
    { text: "Port 25", people: ["25,3306-3307", "25"] },
    { text: "Ports 3306-3307", people: ["25,3306-3307"] },
  ])
  // Ranges that overlap: what both have is said once.
  expect(blockedPorts(["20-30", "25,65535"], same)).toEqual([
    { text: "Ports 20-24, 26-30", people: ["20-30"] },
    { text: "Port 25", people: ["20-30", "25,65535"] },
    { text: "Port 65535", people: ["25,65535"] },
  ])
})

test("a line about some of the chosen people names up to two of them, and counts more", () => {
  expect(whichPeople(["Ben"], 1)).toBe("")
  expect(whichPeople(["Ben"], 2)).toBe("Ben")
  expect(whichPeople(["Ben", "Chloe"], 5)).toBe("Ben and Chloe")
  expect(whichPeople(["Ben", "Chloe", "Eli"], 5)).toBe("3 of the 5 people you chose")
})
