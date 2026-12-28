import { describe, expect, test } from "bun:test"
import { byVersion, isVersion } from "@/lib/releases"

describe("releases", () => {
  test("a version is a real date and a build number", () => {
    expect(["2026.12.23.1", "2028.2.29.12"].every(isVersion)).toBe(true)
    expect(["2026.2.29.1", "2026.13.1.1", "2026.12.23", "dev-abc", ""].some(isVersion)).toBe(false)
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
