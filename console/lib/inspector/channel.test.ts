import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { ApiError } from "@/lib/api"
import { pageFailure, refusalOf, replayReasons } from "@/lib/inspector/channel"

test("a failed read replaces the page only when it is gone or nothing was read yet", () => {
  const down = new ApiError(502, "upstream_unavailable", "down")
  const gone = new ApiError(404, "not_found", "gone")
  expect(pageFailure({ error: down, data: {} })).toBeNull() // the console restarts for a deploy: the open page stays
  expect(pageFailure({ error: down })).toBe("unread")
  expect(pageFailure({ error: gone, data: {} })).toBe("gone")
  expect(pageFailure({ error: null })).toBeNull()
})

test("every refusal of the machine has words", () => {
  const found = (file: string, pattern: RegExp) => [
    ...new Set(
      [...readFileSync(new URL(`../../../cli/internal/${file}`, import.meta.url), "utf8").matchAll(pattern)].map(
        ([, code]) => code,
      ),
    ),
  ]
  const codes = found("hostruntime/inspectorapi/service.go", /http\.Status\w+, "(\w+)"/g)
  expect(codes).toContain("inspector_authority_stale")
  expect(codes.filter((code) => !refusalOf(code))).toEqual([])
  const kept = found("inspector/capture.go", /replayIneligible = "(\w+)"/g)
  expect(kept).toContain("raw_disabled")
  expect(kept.filter((reason) => !replayReasons[reason])).toEqual([])
  const reasons = ["replay.go", "replay_edit.go"].flatMap((file) => found(`inspector/${file}`, /Reason: "(\w+)"/g))
  expect(reasons).toContain("edit_path")
  expect(reasons.filter((reason) => !refusalOf("", reason))).toEqual([])
})
