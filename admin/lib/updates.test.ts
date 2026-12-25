import { expect, test } from "bun:test"
import { behind } from "./updates"

test("only a region behind the server's version can be updated by itself", () => {
  const region = {
    part: "region" as const,
    region: "eu",
    name: "Frankfurt",
    state: "failed" as const,
    version: "2026.12.23",
  }
  expect(behind(region, "2026.12.30")).toBe(true)
  expect(behind({ ...region, version: "2026.12.30" }, "2026.12.30")).toBe(false)
  expect(behind({ ...region, state: "updated" }, "2026.12.30")).toBe(false)
  expect(behind({ ...region, part: "console", region: undefined }, "2026.12.30")).toBe(false)
})
