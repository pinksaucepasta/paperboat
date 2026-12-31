import { expect, test } from "bun:test"
import { limitOf, typists, undecidedText } from "./workspace-policy"

test("who the policy lets type is one short phrase", () => {
  expect(typists([])).toBe("")
  expect(typists(["group:devs"])).toBe("devs")
  expect(typists(["group:devs", "role:admin"])).toBe("devs and admins")
  expect(typists(["group:devs", "role:owner", "user:bo@example.test", "group:qa"])).toBe("devs, the owner and 2 more")
  expect(typists(["group:devs", "*"])).toBe("everyone")
  expect(typists(["role:member"])).toBe("everyone")
})

test("a rule about a person counts before the one for everybody", () => {
  const policy = {
    sharing: "anyone",
    can_type: [],
    everyone: "viewer",
    people: { "bo@example.test": "none" },
    undecided: [],
  } as const
  expect(limitOf({ ...policy, can_type: [], undecided: [] }, "bo@example.test")).toBe("none")
  expect(limitOf({ ...policy, can_type: [], undecided: [] }, "cy@example.test")).toBe("viewer")
})

test("only a domain or an outside address is left to the policy when they join", () => {
  const policy = {
    sharing: "anyone" as const,
    can_type: [],
    everyone: "" as const,
    people: {},
    undecided: ["*@example.test"],
  }
  expect(undecidedText(policy, "*@example.test", "team policy")).toBe("team policy decides when they join")
  expect(undecidedText(policy, "bo@example.test", "team policy")).toBe("")
  expect(undecidedText({ ...policy, undecided: [] }, "*@example.test", "team policy")).toBe("")
})
