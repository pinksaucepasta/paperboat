import { expect, test } from "bun:test"
import { limitOf, typists } from "./workspace-policy"

test("who the policy lets type is one short phrase", () => {
  expect(typists([])).toBe("")
  expect(typists(["group:devs"])).toBe("devs")
  expect(typists(["group:devs", "role:admin"])).toBe("devs and admins")
  expect(typists(["group:devs", "role:owner", "user:bo@example.test", "group:qa"])).toBe("devs, the owner and 2 more")
  expect(typists(["group:devs", "*"])).toBe("everyone")
  expect(typists(["role:member"])).toBe("everyone")
})

test("a rule about a person counts before the one for everybody", () => {
  const policy = { sharing: "anyone", can_type: [], everyone: "viewer", people: { "bo@example.test": "none" } } as const
  expect(limitOf({ ...policy, can_type: [] }, "bo@example.test")).toBe("none")
  expect(limitOf({ ...policy, can_type: [] }, "cy@example.test")).toBe("viewer")
})
