import { describe, expect, test } from "bun:test"
import {
  aheadOf,
  byDecision,
  byVersion,
  isVersion,
  joinFiles,
  latestDecisions,
  releaseFiles,
  requestFile,
  type Request,
  type SignedDecision,
} from "@/lib/releases"

const signed = (policy_revision: number, over: Partial<SignedDecision> = {}): SignedDecision => ({
  id: `b${policy_revision}`,
  release_id: "rel_2026.12.1.1",
  action: "promote",
  version: "2026.12.1.1",
  platform: "linux",
  architecture: "amd64",
  rollout_percentage: 10,
  imported_at: "",
  policy_revision,
  ...over,
})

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
  test("only JSON objects that name their release are signed files", () => {
    expect(releaseFiles('{"release_id":"rel_1","signatures":[]}')).toEqual([
      { release_id: "rel_1", signatures: [] } as never,
    ])
    expect(releaseFiles('[{"release_id":"rel_1"},{"release_id":"rel_2"}]')?.map((f) => f.release_id)).toEqual([
      "rel_1",
      "rel_2",
    ])
    for (const text of ["", "[]", "{", "null", '{"release_id":1}', '[{"release_id":"rel_1"},{}]'])
      expect(releaseFiles(text)).toBeUndefined()
  })
  test("several answer files are read as one list, and a wrong one is not dropped", () => {
    expect(releaseFiles(joinFiles(['{"release_id":"rel_1"}', '[{"release_id":"rel_2"}]']))?.length).toBe(2)
    expect(releaseFiles(joinFiles(['{"release_id":"rel_1"}', "junk"]))).toBeUndefined()
  })
  test("one decision on several systems is one request file", () => {
    const request = (architecture: string, action: Request["action"] = "promote") => ({
      ...signed(1, { architecture, action }),
      status: "pending",
      created_at: "",
    })
    const groups = byDecision([request("amd64"), request("arm64"), request("amd64", "pause")])
    expect(groups.map((g) => g.length)).toEqual([2, 1])
    expect(JSON.parse(requestFile(groups[0]))).toHaveLength(2)
    expect(JSON.parse(requestFile(groups[1])).action).toBe("pause")
  })
  test("one row per version over all systems", () => {
    const row = (version: string, platform: string, machines: number, official = true) => ({
      version,
      platform,
      machines,
      official,
      online: 1,
      users: 1,
      teams: 0,
    })
    expect(
      byVersion([row("1", "linux", 2), row("2", "linux", 3), row("1", "darwin", 4), row("1", "linux", 1, false)]),
    ).toEqual([
      { version: "1", official: true, machines: 6, online: 2, by: { linux: 2, darwin: 4 } },
      { version: "2", official: true, machines: 3, online: 1, by: { linux: 3 } },
      { version: "1", official: false, machines: 1, online: 1, by: { linux: 1 } },
    ])
  })
})
