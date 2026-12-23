import { expect, test } from "bun:test"
import { ApiError } from "@/lib/api"
import { pageFailure } from "@/lib/inspector/channel"

test("a failed read replaces the page only when it is gone or nothing was read yet", () => {
  const down = new ApiError(502, "upstream_unavailable", "down")
  const gone = new ApiError(404, "not_found", "gone")
  expect(pageFailure({ error: down, data: {} })).toBeNull() // the console restarts for a deploy: the open page stays
  expect(pageFailure({ error: down })).toBe("unread")
  expect(pageFailure({ error: gone, data: {} })).toBe("gone")
  expect(pageFailure({ error: null })).toBeNull()
})
