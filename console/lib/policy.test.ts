import { readFileSync } from "node:fs"
import { expect, test } from "bun:test"
import {
  actionLabels,
  configSyncProblems,
  machineActions,
  peopleLine,
  personName,
  reachableMachines,
  reachableTargets,
} from "@/lib/policy"

const base = {
  workspace: "w",
  version: 1,
  policy: "{}",
  digest: "",
  updated_at: "",
  message: "",
  can_edit: "all",
  names: { user_names: {} },
}

test("who reaches a service is said by name, yours first, at most three", () => {
  const names = { user_names: { "ana@b.c": "Ana", "ben@b.c": "Ben", "cy@b.c": "Cy" } }
  expect(peopleLine([], names)).toBe("Nobody")
  expect(peopleLine(["user:ana@b.c"], names)).toBe("Ana")
  expect(peopleLine(["user:ana@b.c", "user:ben@b.c"], names, "Ben@b.c")).toBe("You and Ana")
  const five = ["ana", "ben", "cy", "di", "me"].map((name) => `user:${name}@b.c`)
  expect(peopleLine(five, names, "me@b.c")).toBe("You, Ana, Ben and 2 more")
  expect(peopleLine(five.slice(0, 4), names)).toBe("Ana, Ben, Cy and di@b.c")
})

test("what a member can reach is one row per target, and the machines among them name a token's scope", () => {
  const row = (target: string, action: string, ports?: string) => ({
    subject: "user:a@b.c",
    target,
    action,
    ports,
    reason: "rule" as const,
  })
  const access = [
    row("machine:db", "exec"),
    row("machine:db", "exec"),
    row("machine:db", "private_access", "80,443"),
    row("service:nas/files", "private_access"),
    row("env:team", "env_read"),
  ]
  expect(reachableTargets(access)).toEqual([
    {
      target: "db",
      actions: [
        { action: "exec", ports: undefined },
        { action: "private_access", ports: "80,443" },
      ],
    },
    { target: "service nas/files", actions: [{ action: "private_access", ports: undefined }] },
    { target: "Team ENV", actions: [{ action: "env_read", ports: undefined }] },
  ])
  expect(reachableMachines(access)).toEqual(["db"])
})

test("a person is their name; the e-mail stands in for a missing name and tells apart two who share one", () => {
  const user_names = { "a@b.c": "Ann", "b@b.c": "Bo", "c@b.c": "Bo", "d@b.c": "" }
  expect(personName({ user_names }, "user:a@b.c")).toBe("Ann")
  expect(personName({ user_names }, "user:b@b.c")).toBe("Bo (b@b.c)")
  expect(personName({ user_names }, "user:d@b.c")).toBe("d@b.c")
  expect(personName({ user_names }, "user:gone@b.c")).toBe("gone@b.c")
})

test("every policy action in Go has a console label, and machineActions matches API token scope", () => {
  const source = readFileSync(new URL("../../shared/policy/policy.go", import.meta.url), "utf8")
  const actions = [...source.matchAll(/^\s*Action\w+\s*=\s*"([^"]+)"/gm)].map((match) => match[1])
  expect(actions.length).toBeGreaterThanOrEqual(14)
  for (const action of actions) {
    expect(actionLabels[action], `missing label for ${action}`).toBeTruthy()
  }
  const caps = source.match(/MachineCapabilities\s*=\s*\[\]string\{([^}]+)\}/)?.[1] ?? ""
  const capNames = [...caps.matchAll(/Action(\w+)/g)].map((match) => match[1])
  const byConst = Object.fromEntries(
    [...source.matchAll(/^\s*Action(\w+)\s*=\s*"([^"]+)"/gm)].map((match) => [match[1], match[2]]),
  )
  expect<string[]>([...machineActions]).toEqual([...capNames.map((name) => byConst[name]), "inspect", "replay"])
})

test("config_sync policy error codes include start and team_only", () => {
  expect(configSyncProblems.invalid_start).toBe("Only automatic, and only for a GitHub repository the team connected.")
  expect(configSyncProblems.team_only).toBe("Only in a team's policy.")
})
