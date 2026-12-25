import { expect, test } from "bun:test"
import type { BrowserTerminalAPI, BrowserTerminalEvent } from "@/lib/terminal/browser-terminal-wasm"
import {
  describeUploadFailure,
  lastingConnection,
  openBrowserConnection,
  retryTransient,
  splitBatches,
  type Ticket,
} from "@/lib/terminal/inbox-upload"
import { ApiError } from "@/lib/api"
import { FilePasteError } from "@/lib/terminal/file-paste"

const fingerprint = "a".repeat(64)
const session = { id: "term_1", machineId: "machine_1" }
const ticket = (change: Partial<Ticket> = {}): Ticket => ({
  stream_url: "wss://machine.runtime.example.test/v1/browser-terminal",
  edge_node_id: "edge-1",
  subprotocols: ["paperboat.browser-terminal.e2ee.v1", "pb-ticket.abc"],
  expires_at: new Date(Date.now() + 60_000).toISOString(),
  role: "owner",
  machine_id: "machine_1",
  owner_account_id: "acct_1",
  root_key_id: "root_1",
  root_public_key: "key",
  root_fingerprint: fingerprint,
  ...change,
})

/** The worker's API with only what a connection touches, recording how it was used. */
function fakeBrowser() {
  const calls = {
    discarded: [] as string[],
    left: [] as string[],
    config: undefined as Record<string, unknown> | undefined,
  }
  let callback: ((event: BrowserTerminalEvent) => void) | undefined
  const browser = {
    createIdentity: async () => ({ id: "identity_1", public_key_sha256: "sha" }),
    inspectRoot: async () => ({ root_key_id: "root_1", fingerprint }),
    discardIdentity: (id: string) => calls.discarded.push(id),
    leave: (id: string) => calls.left.push(id),
    connect: async (_: string, config: Record<string, unknown>, cb: (event: BrowserTerminalEvent) => void) => {
      calls.config = config
      callback = cb
      return { id: "connection_1" }
    },
  } as unknown as BrowserTerminalAPI
  return { browser, calls, emit: (event: BrowserTerminalEvent) => callback?.(event) }
}

test("a ticket for this terminal opens the connection with the pinned key, and events carry the connection id", async () => {
  const { browser, calls, emit } = fakeBrowser()
  const seen: string[] = []
  const opened = await openBrowserConnection(browser, {
    session,
    fromSequence: "7",
    fetchTicket: async (key) => (expect(key).toBe("sha"), ticket()),
    onEvent: (id, pin) => seen.push(`${id}:${pin.rootKeyID}`),
  })
  expect(opened?.id).toBe("connection_1")
  // A reattach from the page's sequence asks to resume (not the live boundary); a first attach joins at the boundary.
  expect(calls.config).toMatchObject({
    terminal_session_id: "term_1",
    from_sequence: "7",
    at_live_boundary: false,
    root_key_id: "root_1",
    role: "owner",
  })
  // The worker verifies the machine certificate under the ticket's account: the machine's, not the shell owner's.
  const { browser: teamBrowser, calls: teamCalls } = fakeBrowser()
  await openBrowserConnection(teamBrowser, {
    session,
    fetchTicket: async () => ticket({ owner_account_id: "acct_installer" }),
    onEvent: () => undefined,
  })
  expect(teamCalls.config).toMatchObject({
    owner_account_id: "acct_installer",
    from_sequence: "0",
    at_live_boundary: true,
  })
  expect(calls.discarded).toEqual([]) // the connect took the key
  emit({ type: "attached" })
  expect(seen).toEqual(["connection_1:root_1"])
})

test("the stream URL is the machine's runtime hostname, handed to the worker exactly as the server issued it", async () => {
  // Any managed edge answers this name (a non-holder forwards the TLS stream), so the console never rewrites it
  // to an edge host and never adds a path suffix; the browser terminal path stays /v1/browser-terminal.
  for (const stream_url of [
    "wss://machine.runtime.example.test/v1/browser-terminal",
    "wss://m-1.runtime.example.test:8443/v1/browser-terminal",
  ]) {
    const { browser, calls } = fakeBrowser()
    await openBrowserConnection(browser, {
      session,
      fetchTicket: async () => ticket({ stream_url }),
      onEvent: () => undefined,
    })
    expect(calls.config?.url).toBe(stream_url)
  }
})

test("a ticket for another machine or an insecure address is refused and the key is discarded", async () => {
  for (const change of [
    { machine_id: "machine_2" },
    { stream_url: "ws://machine.runtime.example.test/v1/browser-terminal" },
    { stream_url: "wss://user:pw@machine.runtime.example.test/v1/browser-terminal" },
    { stream_url: "wss://machine.runtime.example.test/v1/browser-terminal#frag" },
    { role: "admin" as never },
  ]) {
    const { browser, calls } = fakeBrowser()
    await expect(
      openBrowserConnection(browser, { session, fetchTicket: async () => ticket(change), onEvent: () => undefined }),
    ).rejects.toThrow()
    expect(calls.discarded).toEqual(["identity_1"])
    expect(calls.config).toBeUndefined()
  }
})

test("a machine key that does not match the ticket's fingerprint is refused", async () => {
  const { browser, calls } = fakeBrowser()
  await expect(
    openBrowserConnection(browser, {
      session,
      fetchTicket: async () => ticket({ root_fingerprint: "b".repeat(64) }),
      onEvent: () => undefined,
    }),
  ).rejects.toThrow()
  expect(calls.discarded).toEqual(["identity_1"])
})

test("canceling before or after the connect leaves nothing open", async () => {
  const before = fakeBrowser()
  expect(
    await openBrowserConnection(before.browser, {
      session,
      canceled: () => true,
      fetchTicket: async () => ticket(),
      onEvent: () => undefined,
    }),
  ).toBeNull()
  expect(before.calls.discarded).toEqual(["identity_1"])

  const after = fakeBrowser()
  let asked = 0
  const result = await openBrowserConnection(after.browser, {
    session,
    canceled: () => ++asked > 2, // true only once the connect has finished
    fetchTicket: async () => ticket(),
    onEvent: () => undefined,
  })
  expect(result).toBeNull()
  expect(after.calls.left).toEqual(["connection_1"])
})

test("upload failures are put in words: file errors, plan limit, anything else", () => {
  expect(describeUploadFailure(new FilePasteError("batch_limit"))).toMatch(/limits/)
  expect(describeUploadFailure(new Error("The machine did not answer in time."))).toBe(
    "The machine did not answer in time.",
  )
  expect(describeUploadFailure(new ApiError(403, "browser_terminal_limit_reached", "x"))).toMatch(
    /browser terminal limit/,
  )
  expect(describeUploadFailure("odd")).toBe("The machine could not be reached.")
})

test("a close that heals on its own is retried after each delay; anything else ends at once", async () => {
  const waited: number[] = []
  const options = { delays: [1, 2, 3], wait: async (ms: number) => void waited.push(ms) }
  let tries = 0
  // The machine closing a connection ("machine_unavailable" is a reconnect outcome) is retried until it opens.
  const result = await retryTransient(async () => {
    if (++tries < 3) throw new ApiError(409, "machine_edge_unavailable", "down")
    return "opened"
  }, options)
  expect([result, tries, waited]).toEqual(["opened", 3, [1, 2]])

  // The plan limit and unknown failures are not retried; neither is anything once canceled.
  for (const reason of [new ApiError(403, "browser_terminal_limit_reached", "limit"), new Error("boom")]) {
    let attempts = 0
    await expect(retryTransient(async () => (attempts++, Promise.reject(reason)), options)).rejects.toBe(reason)
    expect(attempts).toBe(1)
  }
  let canceledTries = 0
  await expect(
    retryTransient(
      async () => (canceledTries++, Promise.reject(new ApiError(409, "machine_edge_unavailable", "down"))),
      { ...options, canceled: () => true },
    ),
  ).rejects.toBeInstanceOf(ApiError)
  expect(canceledTries).toBe(1)

  // After the delays are used up the last failure stands.
  let exhausted = 0
  await expect(
    retryTransient(
      async () => (exhausted++, Promise.reject(new ApiError(409, "machine_edge_unavailable", "down"))),
      options,
    ),
  ).rejects.toBeInstanceOf(ApiError)
  expect(exhausted).toBe(4)
})

test("a lasting connection is opened again when it ends, until it is stopped", async () => {
  const { browser, calls, emit } = fakeBrowser()
  let tickets = 0
  let waits = 0
  const opening = lastingConnection(
    browser,
    {
      session,
      fetchTicket: async () => {
        if (++tickets === 2) throw new TypeError("Failed to fetch") // the network is still away
        return ticket()
      },
      ready: (event) => event.type === "attached",
    },
    async () => void waits++,
  )
  const settle = () => new Promise((resolve) => setTimeout(resolve, 5))
  await settle()
  emit({ type: "attached" })
  const connection = await opening
  expect(connection?.current()).toBe("connection_1")
  emit({ type: "state", state: "transport-error" })
  expect(connection?.current()).toBe("")
  await settle()
  expect([tickets, waits]).toEqual([3, 1])
  emit({ type: "attached" })
  await settle()
  expect(connection?.current()).toBe("connection_1")
  const left = calls.left.length
  connection?.stop()
  emit({ type: "state", state: "closed" })
  await settle()
  expect([tickets, calls.left.length]).toEqual([3, left + 1])
})

test("25 files go in batches of 10, in order, none lost or repeated", () => {
  const files = Array.from({ length: 25 }, (_, at) => `file-${at}`)
  const batches = splitBatches(files)
  expect(batches.map((batch) => batch.length)).toEqual([10, 10, 5])
  expect(batches.flat()).toEqual(files)
  expect(splitBatches(files.slice(0, 10)).length).toBe(1)
  expect(splitBatches(files.slice(0, 1))).toEqual([["file-0"]])
  expect(splitBatches([])).toEqual([])
})
