import { expect, test } from "bun:test"
import { errorDetail, machinesStop } from "@/lib/config-sync"

test("removing a team repository says how many machines stop syncing it", () => {
  expect(machinesStop(1)).toBe("1 machine stops syncing this repository. Files already on them stay.")
  expect(machinesStop(3)).toBe("3 machines stop syncing this repository. Files already on them stay.")
})

test("an unreachable repository blames the team's connection only where the machine uses it", () => {
  expect(errorDetail({ error_code: "repository_unreachable", adopted_team_id: "acme" })).toContain(
    "team’s GitHub connection",
  )
  expect(errorDetail({ error_code: "repository_unreachable" })).toBeUndefined()
  expect(errorDetail({ error_code: "repository_not_allowed" })).toContain("pb config sync apply")
})
