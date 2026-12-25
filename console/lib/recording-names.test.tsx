import { afterEach, expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { lockVault } from "@/lib/envvault/crypto"
import { openRecordingNames, parseCast, renameRecording, type RecordingNames } from "@/lib/recordings"
import { useRecordingTitle } from "@/components/recordings/recording-names"

// A recording's name and what ran in it are end-to-end encrypted: they show only after the vault is unlocked.

const realWorker = (globalThis as { Worker?: unknown }).Worker
const realListener = (globalThis as { addEventListener?: unknown }).addEventListener
afterEach(() => {
  lockVault()
  ;(globalThis as { Worker?: unknown }).Worker = realWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener = realListener
})

const sealed = {
  id: "rec_1",
  kind: "terminal",
  key_generation: 3,
  name_sealed: "nm+/",
  command_sealed: "ab+/cd==",
} as const
const keys = {
  team_id: "team_1",
  viewer_key: { generation: 4, sealed: "vk+/" },
  chain: [{ generation: 4, sealed_previous: "sp+/" }],
}

/** What the vault worker was asked, answering each request with `data`. */
function fakeVault(data: object) {
  const requests: Record<string, unknown>[] = []
  class FakeWorker {
    onmessage?: (event: { data: { id: number; reply: string } }) => void
    onerror?: () => void
    postMessage({ id, request }: { id: number; request: string }) {
      requests.push(JSON.parse(request) as Record<string, unknown>)
      queueMicrotask(() => this.onmessage?.({ data: { id, reply: JSON.stringify({ data }) } }))
    }
    terminate() {}
  }
  ;(globalThis as { Worker: unknown }).Worker = FakeWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  return requests
}

function Title({ startedAt, names }: { startedAt: string; names?: RecordingNames }) {
  const { title, ran } = useRecordingTitle("terminal", startedAt, names)
  return `${title}|${ran ?? ""}`
}

test("unopened names fall back to a kind and the second it started, so two recordings never read the same", () => {
  const first = renderToStaticMarkup(<Title startedAt="2026-12-23T14:32:05Z" />)
  expect(first).toBe("Terminal 2026-12-23 14:32:05 UTC|")
  expect(renderToStaticMarkup(<Title startedAt="2026-12-23T14:32:06Z" />)).not.toBe(first)
})

test("a recording reads as its name with what ran beside it, else as what ran, always as plain text", () => {
  const at = "2026-12-23T14:32:05Z"
  expect(renderToStaticMarkup(<Title startedAt={at} names={{ name: "deploy box", command: "vim" }} />)).toBe(
    "deploy box|vim",
  )
  expect(renderToStaticMarkup(<Title startedAt={at} names={{ command: "<img src=x>" }} />)).toBe("&lt;img src=x&gt;|")
})

test("names are opened by the vault worker with the recording's id, generation and sealed bytes", async () => {
  const requests = fakeVault({ name: "deploy box", command: "uptime" })
  expect(await openRecordingNames(sealed, keys)).toEqual({ name: "deploy box", command: "uptime" })
  // Byte fields travel to the worker as base64url, like every other recording call.
  expect(requests).toEqual([
    {
      action: "recording-names-open",
      team_id: "team_1",
      recording_id: "rec_1",
      key_generation: 3,
      viewer_key: { generation: 4, sealed: "vk-_" },
      chain: [{ generation: 4, sealed_previous: "sp-_" }],
      name_sealed: "nm-_",
      command_sealed: "ab-_cd",
    },
  ])
})

test("a rename sends the server only the sealed name", async () => {
  const requests = fakeVault({ name_sealed: "ne-_" })
  const realFetch = globalThis.fetch
  const sent: unknown[] = []
  globalThis.fetch = (async (url: unknown, init?: RequestInit) => {
    // It still runs, so it cannot be shared.
    if (String(url).endsWith("/share"))
      return Response.json({ error: { code: "recording_active", message: "It is still running." } }, { status: 409 })
    sent.push(init?.body)
    return Response.json({ data: { name_sealed: "ne+/" } })
  }) as typeof fetch
  try {
    await renameRecording(sealed, keys, "prod box")
  } finally {
    globalThis.fetch = realFetch
  }
  expect(requests[0]).toMatchObject({
    action: "recording-name-seal",
    recording_id: "rec_1",
    key_generation: 3,
    name: "prod box",
  })
  expect(sent).toEqual([JSON.stringify({ name_sealed: "ne+/" })])
})

test("an exec recording's decrypted header gives the player its command and user", () => {
  const line = (paperboat: object) =>
    `${JSON.stringify({ version: 2, width: 120, height: 40, timestamp: 1, paperboat })}\n[0.1,"o","up\\r\\n"]\n`
  expect(parseCast(line({ kind: "exec", argv: ["systemctl", "status", "nginx"], run_as: "root" })).exec).toEqual({
    command: "systemctl status nginx",
    runAs: "root",
  })
  expect(parseCast(line({ kind: "exec", argv: ["uptime"] })).exec).toEqual({ command: "uptime" })
  expect(parseCast(line({ recording: "rec_1", session: "s" })).exec).toBeUndefined()
  expect(parseCast(line({ kind: "exec", argv: "uptime" })).exec).toBeUndefined()
})
