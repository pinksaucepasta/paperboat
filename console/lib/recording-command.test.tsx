import { afterEach, expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { lockVault } from "@/lib/envvault/crypto"
import { openRecordingCommand, parseCast } from "@/lib/recordings"
import { CommandText } from "@/components/recordings/recording-command"

// L11 exec recording: the command line is end-to-end encrypted; the list shows it only after the vault is unlocked.

const realWorker = (globalThis as { Worker?: unknown }).Worker
const realListener = (globalThis as { addEventListener?: unknown }).addEventListener
afterEach(() => {
  lockVault()
  ;(globalThis as { Worker?: unknown }).Worker = realWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener = realListener
})

test("a locked viewer sees the unlock prompt, never the command", () => {
  const html = renderToStaticMarkup(<CommandText unlocked={false} command="rm -rf /srv/secret" />)
  expect(html).toContain("Unlock to see command")
  expect(html).toContain('data-recording-command="locked"')
  expect(html).not.toContain("secret")
})

test("an unlocked viewer sees the opened command as plain text, the full line on hover", () => {
  const command = `echo "<img src=x onerror=alert(1)>" && deploy --env prod`
  const html = renderToStaticMarkup(<CommandText unlocked command={command} />)
  expect(html).toContain('data-recording-command="open"')
  expect(html).not.toContain("<img")
  expect(html).toContain("&lt;img src=x onerror=alert(1)&gt;")
  expect(html).toContain(`title="echo &quot;&lt;img`)
  expect(renderToStaticMarkup(<CommandText unlocked />)).toContain("Opening command")
  expect(renderToStaticMarkup(<CommandText unlocked failed />)).toContain("Command unavailable")
})

test("the command is opened by the vault worker with the recording's id, generation and sealed bytes", async () => {
  const requests: Record<string, unknown>[] = []
  class FakeWorker {
    onmessage?: (event: { data: { id: number; reply: string } }) => void
    onerror?: () => void
    postMessage({ id, request }: { id: number; request: string }) {
      requests.push(JSON.parse(request) as Record<string, unknown>)
      queueMicrotask(() => this.onmessage?.({ data: { id, reply: JSON.stringify({ data: { command: "uptime" } }) } }))
    }
    terminate() {}
  }
  ;(globalThis as { Worker: unknown }).Worker = FakeWorker
  ;(globalThis as { addEventListener?: unknown }).addEventListener ??= () => {}
  const keys = { team_id: "team_1", viewer_key: { generation: 4, sealed: "vk+/" }, chain: [{ generation: 4, sealed_previous: "sp+/" }] }
  const command = await openRecordingCommand({ id: "rec_1", key_generation: 3, command_sealed: "ab+/cd==" }, keys)
  expect(command).toBe("uptime")
  // Byte fields travel to the worker as base64url, like every other recording call.
  expect(requests).toEqual([
    {
      action: "recording-command-open",
      team_id: "team_1",
      recording_id: "rec_1",
      key_generation: 3,
      viewer_key: { generation: 4, sealed: "vk-_" },
      chain: [{ generation: 4, sealed_previous: "sp-_" }],
      command_sealed: "ab-_cd",
    },
  ])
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
