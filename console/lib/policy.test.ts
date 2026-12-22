import { describe, expect, test } from "bun:test"
import { parsePolicy, reachableMachines, reachableTargets, savedBy, setDefaultAccess, type Policy } from "@/lib/policy"

const base = { workspace: "w", version: 1, policy: "{}", digest: "", updated_at: "", message: "", can_edit: "all", names: {} }

test("a policy the server saved itself (no updated_by) has no author instead of crashing the editor", () => {
  expect(savedBy(base as unknown as Policy)).toBe("")
  expect(savedBy({ ...base, updated_by: "user:a@b.c" } as unknown as Policy)).toBe(" by a@b.c")
  expect(savedBy({ ...base, updated_by: "user:a@b.c", updated_with_api_token: "ci" } as unknown as Policy)).toBe(
    " by a@b.c with API token ci",
  )
  expect(savedBy({ ...base, updated_by: "user:a@b.c", updated_with_recipe: "ci" } as unknown as Policy)).toBe(
    " by a@b.c with recipe ci",
  )
})

test("what a member can reach is one row per target, and the machines among them name a token's scope", () => {
  const row = (target: string, action: string, ports?: string) => ({ subject: "user:a@b.c", target, action, ports, reason: "rule" as const })
  const access = [row("machine:db", "exec"), row("machine:db", "exec"), row("machine:db", "private_access", "80,443"), row("service:nas/files", "private_access"), row("env:team", "env_read")]
  expect(reachableTargets(access)).toEqual([
    { target: "db", actions: [{ action: "exec", ports: undefined }, { action: "private_access", ports: "80,443" }] },
    { target: "service nas/files", actions: [{ action: "private_access", ports: undefined }] },
    { target: "Team ENV", actions: [{ action: "env_read", ports: undefined }] },
  ])
  expect(reachableMachines(access)).toEqual(["db"])
})

describe("setDefaultAccess", () => {
  test("adds the setting and keeps comments", () => {
    const text = '// {"default_access": 1}\n{\n  // Who can use what.\n  "rules": [],\n}\n'
    const out = setDefaultAccess(text, "previews", "private")!
    expect(parsePolicy(out)).toEqual({ default_access: { previews: "private" }, rules: [] })
    expect(out).toContain("// Who can use what.")
  })
  test("changes one kind and keeps the other", () => {
    const text = '{"rules": [{"note": "default_access"}], "default_access": {"tunnels": "team"}, "tags": {}}'
    const out = setDefaultAccess(text, "previews", "private")!
    expect(parsePolicy(out)).toEqual({ rules: [{ note: "default_access" }], default_access: { tunnels: "team", previews: "private" }, tags: {} } as never)
  })
  test("works on an empty file and refuses a broken one", () => {
    expect(JSON.parse(setDefaultAccess("{}", "tunnels", "public")!)).toEqual({ default_access: { tunnels: "public" } })
    expect(setDefaultAccess('{"rules": [', "tunnels", "public")).toBeUndefined()
  })
})
