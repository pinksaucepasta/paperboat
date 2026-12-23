import { describe, expect, test } from "bun:test"
import { aheadOf, byVersion, isVersion, latestDecisions, releaseFile, type SignedDecision } from "@/lib/releases"

const signed = (policy_revision: number, over: Partial<SignedDecision> = {}): SignedDecision => ({ id: `b${policy_revision}`, release_id: "rel_2026.12.1.1", action: "promote", version: "2026.12.1.1", platform: "linux", architecture: "amd64", rollout_percentage: 10, imported_at: "", policy_revision, ...over })

describe("releases", () => {
  test("a version is a real date and a build number", () => {
    expect(["2026.12.23.1", "2028.2.29.12"].every(isVersion)).toBe(true)
    expect(["2026.2.29.1", "2026.13.1.1", "2026.12.23", "dev-abc", ""].some(isVersion)).toBe(false)
  })
  test("a new decision counts on from the last one of the same version and system", () => {
    const all = [signed(3), signed(1), signed(7, { architecture: "arm64" })]
    expect(latestDecisions(all).map((d) => d.policy_revision)).toEqual([3, 7])
    expect(aheadOf(signed(0), all)).toBe(4)
    expect(aheadOf(signed(0, { version: "2026.12.2.1" }), all)).toBe(1)
  })
  test("only a JSON object that names its release is a signed file", () => {
    expect(releaseFile('{"release_id":"rel_1","signatures":[]}')?.release_id).toBe("rel_1")
    for (const text of ["", "[]", "{", "null", '{"release_id":1}']) expect(releaseFile(text)).toBeUndefined()
  })
  test("one row per version over all systems", () => {
    const row = (version: string, platform: string, machines: number, official = true) => ({ version, platform, machines, official, online: 1, users: 1, teams: 0 })
    expect(byVersion([row("1", "linux", 2), row("2", "linux", 3), row("1", "darwin", 4), row("1", "linux", 1, false)])).toEqual([
      { version: "1", official: true, machines: 6, online: 2, by: { linux: 2, darwin: 4 } },
      { version: "2", official: true, machines: 3, online: 1, by: { linux: 3 } },
      { version: "1", official: false, machines: 1, online: 1, by: { linux: 1 } },
    ])
  })
})
