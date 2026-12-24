import { expect, test } from "bun:test"
import { updateView } from "@/lib/machine-update"

const update = (state: string, error_code?: string) =>
  updateView({ state, error_code, current_version: "2026.12.23.1", target_version: "2026.12.23.3" })

test("a waiting update says why it waits, and offers a button only where one helps", () => {
  expect(update("deferred")).toEqual({ kind: "offer", label: "Update waiting", action: "Update" })
  expect(update("deferred", "a_code_from_later")).toEqual(update("deferred"))
  expect(update("deferred", "automatic_off")?.label).toBe("Update available")
  expect(update("deferred", "below_minimum")?.label).toBe("Update needed")
  expect(update("deferred", "waiting_ssh")).toEqual({
    kind: "offer",
    label: "Waiting for an open SSH session",
    action: "Update now",
  })
  expect(update("deferred", "version_withdrawn")?.kind).toBe("problem")
  expect(update("deferred", "version_unknown")?.kind).toBe("problem")
  expect(update("rolled_back")?.label).toBe("Update to 2026.12.23.3 failed, back on 2026.12.23.1")
  expect(update("healthy")).toBeNull()
})
