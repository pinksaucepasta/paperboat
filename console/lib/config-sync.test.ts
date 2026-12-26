import { expect, test } from "bun:test"
import { errorDetail, machinesStop, teamReconnect, teamReconnectPath } from "@/lib/config-sync"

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

test("coming back from GitHub goes on only with the repository and for the person it began with", () => {
  const path = teamReconnectPath("acme", "4242", "usr_1")
  expect(teamReconnect(path, "usr_1")).toEqual({ team: "acme", repository: "4242" })
  expect(teamReconnect(path, "usr_2")).toBeUndefined()
  expect(teamReconnect(path)).toBeUndefined()
  expect(teamReconnect("/config", "usr_1")).toBeUndefined()
  expect(teamReconnect(undefined, "usr_1")).toBeUndefined()
})
