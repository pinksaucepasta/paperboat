import { expect, test } from "bun:test"
import openapi from "../../server/docs/openapi.json"
import {
  actionLabels,
  errorDetail,
  reasonLabel,
  machinesStop,
  syncState,
  teamReconnect,
  teamReconnectPath,
  teamRequestDetail,
  replacesText,
  warningText,
  type ConfigEnvironment,
} from "@/lib/config-sync"

test("every reason and way out a machine can send has words", () => {
  const { ConfigSyncPathSummary, ConfigSyncRecoveryAction } = openapi.components.schemas
  const reasons = ConfigSyncPathSummary.properties.reason.enum
  expect(reasons.filter((code) => !reasonLabel(code))).toEqual([])
  expect(ConfigSyncRecoveryAction.enum.filter((code) => !actionLabels([code]).length)).toEqual([])
})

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

test("warning text names the chosen repository on start or change and keeps server wording otherwise", () => {
  const none = "Anyone who can open this repository can read the synced files, old versions included."
  const current = "Anyone who can open ana/dotfiles can read the synced files, old versions included."
  expect(warningText(none)).toBe(none)
  expect(warningText(none, "ana/dotfiles")).toBe(current)
  expect(warningText(current, "work/$cfg", "ana/dotfiles")).toBe(
    "Anyone who can open work/$cfg can read the synced files, old versions included.",
  )
  expect(warningText("Custom server text.", "ana/dotfiles")).toBe("Custom server text.")
})

test("what a change replaces is named, with the branches where the names are the same", () => {
  expect(replacesText("nas", { name: "me/dotfiles", branch: "main" }, { name: "acme/config", branch: "main" })).toBe(
    "nas now syncs from me/dotfiles. It will sync from acme/config instead. Files already on it stay until the new repository changes them.",
  )
  expect(replacesText("nas", { name: "acme/config", branch: "main" }, { name: "acme/config", branch: "live" })).toBe(
    "nas now syncs from acme/config (main). It will sync from acme/config (live) instead. Files already on it stay until the new repository changes them.",
  )
})

test("team sync request detail shows the branch or that its paths changed", () => {
  expect(teamRequestDetail({ repository_name: "acme/config", branch: "main", changed: false })).toBe(
    "acme/config · main",
  )
  expect(teamRequestDetail({ repository_name: "acme/config", branch: "main", changed: true })).toBe(
    "acme/config · its paths changed",
  )
})

test("team_request and team_failure mark the row as needing attention with an amber dot", () => {
  const base: ConfigEnvironment = {
    machine_id: "m1",
    environment_id: "env_1",
    alias: "laptop",
    state: "disabled",
    automatic_updates: false,
    managed_path_count: 0,
    conflicts: [],
    review: [],
    skipped: [],
    recovery_actions: [],
  }
  const request = {
    machine_id: "m1",
    machine_name: "laptop",
    team_id: "acme",
    team_name: "Acme",
    repository_id: "repo_1",
    repository_name: "acme/config",
    branch: "main",
    changed: false,
  }
  expect(syncState({ ...base, team_request: request })).toEqual({
    ok: false,
    label: "Waiting for you",
    attention: true,
    danger: false,
  })
  expect(syncState({ ...base, state: "healthy", team_request: { ...request, changed: true } })).toEqual({
    ok: false,
    label: "Waiting for you",
    attention: true,
    danger: false,
  })
  expect(syncState({ ...base, team_failure: "Repository access expired" })).toEqual({
    ok: false,
    label: "Couldn’t start",
    attention: true,
    danger: false,
  })
  for (const error_code of ["review_required", "configuration_changed"]) {
    expect(syncState({ ...base, state: "pending", error_code })).toMatchObject({
      label: "Waiting for approval",
      attention: true,
    })
    expect(errorDetail({ error_code })).toBeDefined()
  }
  expect(syncState({ ...base, state: "pending", error_code: "lease_busy" }).label).toBe("Syncing")
})
