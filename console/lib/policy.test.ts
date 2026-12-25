import { expect, test } from "bun:test"
import { personName, reachableMachines, reachableTargets, type Policy } from "@/lib/policy"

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
