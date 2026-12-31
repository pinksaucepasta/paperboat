import { expect, test } from "bun:test"
import type { Machine } from "@/lib/api"
import { noTerminalReason } from "@/components/terminal/new-terminal"

const machine = (online: boolean, permissions: string[] = ["terminal"]) =>
  ({
    online,
    state: online ? "online" : "offline",
    permissions,
    capabilities: { terminal_host: { configured: true, observed: true } },
  }) as unknown as Machine

test("New terminal says what is missing when no machine is ready", () => {
  expect(noTerminalReason(undefined)).toBeUndefined()
  expect(noTerminalReason([machine(false), machine(true)])).toBeUndefined()
  expect(noTerminalReason([])).toStartWith("No machines yet")
  expect(noTerminalReason([machine(false)])).toStartWith("No machine is online")
  expect(noTerminalReason([machine(false), machine(true, [])])).toStartWith("No online machine lets you")
})
