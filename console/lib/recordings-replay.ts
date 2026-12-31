"use client"

import { useEffect, useState } from "react"
import { api, ApiError } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { parseCast, recordingVault, SegmentFramer, toBase64, type Cast, type Replay } from "@/lib/recordings"
import { connectConfig, verifyTicketKey } from "@/lib/terminal/browser-root-key"
import { loadBrowserTerminal, type BrowserTerminalEvent } from "@/lib/terminal/browser-terminal-wasm"

/** What reads a recording's bytes: a machine's channel, or the team bucket's signed downloads. */
type Answer = Partial<
  Pick<
    Replay,
    | "machine_id"
    | "stream_url"
    | "subprotocols"
    | "owner_account_id"
    | "root_key_id"
    | "root_public_key"
    | "root_fingerprint"
    | "segments"
  >
> & {
  recording_id: string
}

/**
 * Whose recording is read: one's own (ownReplay) or a shared one (lib/recording-share.ts). `request` asks the server,
 * which audits it, for the machine's copy or the bucket's; `open` has the vault worker open its key and answers the
 * reader's handle.
 */
export type ReplaySource<A extends Answer> = {
  request: (how: { browser_public_key_sha256: string } | { source: "bucket"; complete?: boolean }) => Promise<A>
  open: (answer: A) => Promise<string>
}

export type ReplayLoad<A> =
  | { phase: "loading"; received: number; total: number }
  | { phase: "ready"; cast: Cast; answer: A }
  | { phase: "failed"; error: unknown }

export type OwnReplay = Replay & { recording_id: string }

export const ownReplay = (id: string): ReplaySource<OwnReplay> => ({
  request: async (how) => ({
    ...(await api<Replay>(`recordings/${encodeURIComponent(id)}/replay`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(how),
      cache: "no-store",
    })),
    recording_id: id,
  }),
  open: async (replay) => {
    const { handle } = await recordingVault<{ handle: string }>({
      action: "recording-open",
      team_id: replay.team_id,
      recording_id: id,
      key_generation: replay.key_generation,
      viewer_key: replay.viewer_key,
      chain: replay.chain,
    })
    return handle
  },
})

/** The largest segment file any recording holds (cli/internal/recording MaxSegmentFile: 4 MiB plus its header). */
const maxSegmentFile = 4 * 1024 * 1024 + 64 * 1024

async function readBounded(response: Response, limit: number): Promise<ArrayBuffer> {
  const reader = response.body?.getReader()
  if (!reader) throw new ApiError(0, "bucket_unavailable", "The team bucket sent no data.")
  const chunks: Uint8Array[] = []
  let size = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    size += value.byteLength
    if (size > limit) {
      void reader.cancel()
      throw new ApiError(0, "bucket_unavailable", "The team bucket sent more than a recording segment can hold.")
    }
    chunks.push(value)
  }
  const file = new Uint8Array(size)
  let offset = 0
  for (const chunk of chunks) {
    file.set(chunk, offset)
    offset += chunk.byteLength
  }
  return file.buffer
}

/** Why the machine could not serve the recording: its copy is gone or it cannot be reached. */
const machineGone = (error: unknown) =>
  error instanceof ApiError &&
  ["recording_deleted", "machine_unavailable", "connection_failed", "connection_lost"].includes(error.code)

/**
 * Plays the copy in the team bucket: the server writes the replay audit event and signs one download per archived
 * segment; the vault worker opens the key and every segment in order. With `complete`, only a copy of the whole
 * recording. The bucket must allow this console's address (CORS) for the browser to read it.
 */
async function loadArchive<A extends Answer>(
  source: ReplaySource<A>,
  update: (next: ReplayLoad<A>) => void,
  setHandle: (handle: string) => void,
  stopped: () => boolean,
  complete: boolean,
) {
  const answer = await source.request({ source: "bucket", ...(complete && { complete }) })
  const segments = answer.segments ?? []
  const handle = await source.open(answer)
  setHandle(handle)
  const texts: string[] = []
  for (const [index, segment] of segments.entries()) {
    if (stopped()) return
    update({ phase: "loading", received: index, total: segments.length })
    let file: ArrayBuffer
    try {
      const response = await fetch(segment.url, { headers: segment.headers, cache: "no-store", redirect: "error" })
      if (response.status === 404)
        throw new ApiError(404, "recording_not_in_storage", "This recording was not found in the storage.")
      if (!response.ok)
        throw new ApiError(
          response.status,
          "bucket_unavailable",
          "Couldn’t read this recording from the team bucket. Check the bucket’s permissions and CORS settings, then try again.",
        )
      file = await readBounded(response, maxSegmentFile)
    } catch (error) {
      if (error instanceof ApiError) throw error
      throw new ApiError(
        0,
        "bucket_unreachable",
        "The browser couldn’t read the team bucket. Its CORS settings must allow this console’s address.",
      )
    }
    const text = await recordingVault<{ text: string }>({
      action: "recording-segment",
      handle,
      file: toBase64(new Uint8Array(file)),
    })
    texts.push(text.text)
  }
  if (!stopped()) update({ phase: "ready", cast: parseCast(texts.join("")), answer })
}

/**
 * Loads one recording into memory (`source`: the same object until it is another one), from the bucket or its machine.
 * For the machine's copy the server writes the replay audit event and answers with a single-use browser ticket and the
 * sealed key; the machine streams the ciphertext over the end-to-end channel; the vault worker opens the key and every
 * segment (checking their order and chain). Nothing is decrypted outside the worker.
 */
export function useRecordingReplay<A extends Answer>(
  source: ReplaySource<A>,
  attempt: number,
  enabled: boolean,
): ReplayLoad<A> {
  const [load, setLoad] = useState<ReplayLoad<A>>({ phase: "loading", received: 0, total: 0 })
  useEffect(() => {
    if (!enabled) return
    let stopped = false
    let leave = () => {}
    let handle = ""
    const update = (next: ReplayLoad<A>) => !stopped && setLoad(next)
    const close = () => handle && void vaultCrypto({ action: "recording-close", handle }).catch(() => undefined)
    const keep = (next: string) => {
      close()
      handle = next
      if (stopped) close()
    }
    // A whole copy in the bucket first: it costs the machine nothing. Without one the machine's; when the machine is gone
    // or offline too, what the bucket has of it.
    let archiveTried = false
    const fail = (error: unknown) => {
      leave()
      if (!machineGone(error) || archiveTried) return update({ phase: "failed", error })
      archiveTried = true
      void loadArchive(source, update, keep, () => stopped, false).catch((archiveError) =>
        update({
          phase: "failed",
          error:
            archiveError instanceof ApiError &&
            ["bucket_not_configured", "recording_not_archived"].includes(archiveError.code)
              ? error
              : archiveError,
        }),
      )
    }
    update({ phase: "loading", received: 0, total: 0 })
    void (async () => {
      const whole = await loadArchive(source, update, keep, () => stopped, true).then(
        () => true,
        () => false,
      )
      if (whole || stopped) return
      update({ phase: "loading", received: 0, total: 0 })
      const runtime = await loadBrowserTerminal()
      const identity = await runtime.createIdentity()
      if ("error" in identity) throw new Error(identity.message)
      const answer = await source.request({ browser_public_key_sha256: identity.public_key_sha256 })
      keep(await source.open(answer))
      const { stream_url, subprotocols, machine_id, owner_account_id, root_public_key, root_fingerprint, root_key_id } =
        answer
      // Only a shared recording's answer comes without them: the page names it although its machine is offline.
      if (
        !stream_url ||
        !subprotocols ||
        !machine_id ||
        !owner_account_id ||
        !root_public_key ||
        !root_fingerprint ||
        !root_key_id
      )
        throw new ApiError(0, "machine_unavailable", "")
      const pin = await verifyTicketKey(runtime, owner_account_id, root_public_key, root_fingerprint, root_key_id)
      if (stopped) return
      // One read replays the whole recording as one stream (the worker fetches it a segment at a time).
      // Segments open strictly in order: the worker's reader checks each against the one before.
      const framer = new SegmentFramer()
      const texts: string[] = []
      let opening = Promise.resolve()
      let received = 0
      let total = 0
      let connection = ""
      const onEvent = (event: BrowserTerminalEvent) => {
        if (stopped) return
        if (event.type === "state" && event.state === "connected")
          void runtime.recordingRead(connection, answer.recording_id).then((read) => {
            if (!read.result) return fail(new ApiError(0, read.error ?? "recording_unavailable", read.message ?? ""))
            if (read.result.segments === 0)
              return fail(new Error("This recording has no output yet. If it just started, try again in a moment."))
            total = read.result.bytes
            update({ phase: "loading", received, total })
          }, fail)
        else if (event.type === "output" && event.data && event.start_sequence) {
          try {
            received += event.data.byteLength
            update({ phase: "loading", received, total })
            for (const file of framer.push(Number(event.start_sequence), event.data))
              opening = opening.then(async () => {
                const opened = await recordingVault<{ text: string }>({
                  action: "recording-segment",
                  handle,
                  file: toBase64(file),
                })
                texts.push(opened.text)
              })
          } catch (error) {
            fail(error)
          }
        } else if (event.type === "event" && (event.payload as { event?: string })?.event === "recording_stream_end")
          void opening
            .then(() => {
              if (framer.pending) throw new Error("The recording stream ended inside a segment.")
              leave()
              update({ phase: "ready", cast: parseCast(texts.join("")), answer })
            })
            .catch(fail)
        else if (
          event.type === "state" &&
          ["denied", "closed", "transport-error", "reconnecting"].includes(event.state ?? "")
        )
          fail(
            new ApiError(
              0,
              event.code ?? "connection_lost",
              event.message ?? "The connection to the machine was lost.",
            ),
          )
      }
      const result = await runtime.connect(
        identity.id,
        connectConfig(stream_url, subprotocols, machine_id, pin, { mode: "recording" }),
        onEvent,
      )
      if (!result.id)
        throw new ApiError(0, result.error ?? "connection_failed", result.message ?? "The machine couldn’t be reached.")
      connection = result.id
      leave = () => runtime.leave(result.id!)
      if (stopped) leave()
    })().catch(fail)
    return () => {
      stopped = true
      leave()
      close()
    }
  }, [source, attempt, enabled])
  return load
}
