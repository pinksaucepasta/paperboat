import { expect, test } from "bun:test"

import { pauseText } from "./transfer-mode"

test("a paused transfer says what it waits for", () => {
  expect(pauseText("destination_offline", "nas")).toBe("nas is offline. It continues when it is back.")
  expect(pauseText("no_eligible_path", "nas")).toStartWith("Waiting for a direct connection")
  expect(pauseText(undefined, "nas")).toBe("Paused")
})
