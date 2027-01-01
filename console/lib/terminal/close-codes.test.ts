import { describe, expect, test } from "bun:test"
import { ApiError } from "@/lib/api"
import {
  endedMessage,
  nextReconnectDelay,
  reconnectWait,
  terminalCloseCodes,
  ticketCloseCode,
  workerCloseCode,
} from "@/lib/terminal/close-codes"

const refusal = (status: number, code: string) => new ApiError(status, code, "stub")

describe("terminal close codes", () => {
  test("a socket close names its own outcome", () => {
    expect(workerCloseCode({ state: "transport-error", code: "machine_unavailable" })).toBe("machine_unavailable")
    expect(workerCloseCode({ state: "transport-error", code: "terminal_service_unavailable" })).toBe(
      "terminal_service_unavailable",
    )
    expect(terminalCloseCodes.machine_unavailable.phase).toBe("reconnect")
    expect(terminalCloseCodes.machine_unavailable.message).toMatch(/machine is unavailable/)
  })
  test("a revoked close asks for a fresh ticket instead of showing 'removed' (the owner is revoked by every policy change)", () => {
    expect(terminalCloseCodes.revoked).toEqual({ phase: "reconnect", message: "", silent: true })
    expect(ticketCloseCode(refusal(403, "forbidden"))).toBe("no_access")
  })
  test("a moved close (pb update, 4301) reattaches at once with no message", () => {
    expect(workerCloseCode({ state: "reconnecting", code: "moved" })).toBe("moved")
    expect(terminalCloseCodes.moved).toEqual({ phase: "reconnect", message: "", silent: true, immediate: true })
  })
  test("only the first moved close after an attach skips the backoff, so a generation that keeps answering moved cannot loop", () => {
    const moved = terminalCloseCodes.moved
    let spent = false
    const close = () => {
      const wait = reconnectWait(moved, spent)
      if (moved.immediate) spent = true
      return wait
    }
    expect(close()).toBe(0)
    expect(close()).toBeUndefined() // the second in a row waits for the backoff
    spent = false // a successful attach
    expect(close()).toBe(0)
    expect(reconnectWait(terminalCloseCodes.edge_unavailable, false)).toBeUndefined()
  })
  test("a stall (10 s without a heartbeat) is shown, then reconnects", () => {
    expect(workerCloseCode({ state: "reconnecting", code: "connection_stalled" })).toBe("stalled")
    expect(terminalCloseCodes.stalled.phase).toBe("reconnect")
    expect(terminalCloseCodes.stalled.message).toMatch(/stopped answering/)
  })
  test("an ended terminal names its exit status when the machine sent one", () => {
    expect(endedMessage(terminalCloseCodes.ended, "exited 143 (SIGTERM)")).toBe(
      "This terminal has ended: exited 143 (SIGTERM).",
    )
    expect(endedMessage(terminalCloseCodes.ended)).toBe("This terminal has ended.")
    expect(endedMessage(terminalCloseCodes.no_access, "exited 0")).toBe(terminalCloseCodes.no_access.message)
  })
  test("in-channel host codes map onto the table, unknown ones fall back by state", () => {
    expect(workerCloseCode({ state: "reconnecting", code: "credential_expired" })).toBe("expired")
    expect(workerCloseCode({ state: "denied", code: "something_new" })).toBe("no_access")
    expect(workerCloseCode({ state: "closed" })).toBe("ended")
    expect(workerCloseCode({ state: "reconnecting", code: "output_backpressure" })).toBeNull()
  })
  test("ticket refusals: a missing terminal has ended, it is not an access problem", () => {
    expect(ticketCloseCode(refusal(404, "not_found"))).toBe("ended")
    expect(ticketCloseCode(refusal(404, "not_found"), true)).toBe("access_ended")
    expect(ticketCloseCode(refusal(404, "terminal_code_unavailable"), true)).toBe("access_ended")
    expect(terminalCloseCodes.access_ended).toEqual({
      phase: "denied",
      message: "This terminal has closed or is no longer shared with you. Ask its owner.",
    })
    expect(ticketCloseCode(refusal(409, "terminal_session_closed"), true)).toBe("ended")
    expect(ticketCloseCode(refusal(403, "forbidden"))).toBe("no_access")
    expect(ticketCloseCode(refusal(409, "machine_edge_unavailable"))).toBe("machine_unavailable")
    expect(ticketCloseCode(refusal(409, "browser_terminal_limit_reached"))).toBe("limit")
    expect(ticketCloseCode(refusal(0, "network"))).toBe("edge_unavailable")
    expect(ticketCloseCode(new Error("x"))).toBeNull()
  })
})

describe("reconnect delay", () => {
  test("the first minute of an outage retries every second, then every 2 s", () => {
    expect(nextReconnectDelay(1000, 0)).toBe(1000)
    expect(nextReconnectDelay(1000, 59_999)).toBe(1000)
    expect(nextReconnectDelay(1000, 60_000)).toBe(2000)
    expect(nextReconnectDelay(2000, 90_000)).toBe(2000)
    expect(nextReconnectDelay(15_000, 600_000)).toBe(2000)
  })
})
