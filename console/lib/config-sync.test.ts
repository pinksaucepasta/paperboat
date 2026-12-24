import { expect, test } from "bun:test"
import { configSyncRule, errorDetail, machinesStop } from "@/lib/config-sync"

test("a team repository's copied rule names its address and branch for every machine", () => {
  expect(JSON.parse(configSyncRule({ url: "https://github.example.test/acme/dotfiles.git", default_branch: "trunk" }))).toEqual({
    dst: ["machine:*"],
    repository: "https://github.example.test/acme/dotfiles.git",
    branch: "trunk",
  })
})

test("removing a team repository says how many machines stop syncing it", () => {
  expect(machinesStop(1)).toBe("1 machine stops syncing this repository. Files already on them stay.")
  expect(machinesStop(3)).toBe("3 machines stop syncing this repository. Files already on them stay.")
})

test("an unreachable repository blames the team's connection only where the machine uses it", () => {
  expect(errorDetail({ error_code: "repository_unreachable", adopted_team_id: "acme" })).toContain("team’s GitHub connection")
  expect(errorDetail({ error_code: "repository_unreachable" })).toBeUndefined()
  expect(errorDetail({ error_code: "repository_not_allowed" })).toContain("pb config sync apply")
})
