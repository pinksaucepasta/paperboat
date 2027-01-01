import { expect, test } from "bun:test"
import { maskEvent } from "@/lib/sentry-mask"
import { terminalFailure } from "@/lib/terminal/terminal-failure"

test("the report of a terminal failure keeps the page's own message", () => {
  const error = terminalFailure("terminal_no_screen", "terminal attach without a screen")
  const sent = maskEvent(
    { type: undefined, exception: { values: [{ type: "Error", value: error.message }] } },
    { originalException: error },
  )
  expect(sent.exception?.values?.[0]?.value).toBe("terminal attach without a screen")
})
