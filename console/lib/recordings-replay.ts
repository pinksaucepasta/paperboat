"use client"

import { useEffect, useState } from "react"
import { api, ApiError } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { parseCast, recordingVault, SegmentFramer, toBase64, type Cast, type Replay } from "@/lib/recordings"
import { verifyTicketKey } from "@/lib/terminal/browser-root-key"
import { loadBrowserTerminal, type BrowserTerminalEvent } from "@/lib/terminal/browser-terminal-wasm"

/** The browser form of a replay answer carries the channel's connect fields. */
type BrowserReplay = Replay & Required<Pick<Replay, "stream_url" | "subprotocols" | "owner_account_id" | "root_key_id" | "root_public_key" | "root_fingerprint">>

export type ReplayLoad =
  | { phase: "loading"; received: number; total: number }
  | { phase: "ready"; cast: Cast; machineId: string }
  | { phase: "failed"; error: unknown }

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
  error instanceof ApiError && ["recording_deleted", "machine_unavailable", "connection_failed", "connection_lost"].includes(error.code)

/**
 * Plays the copy in the team bucket: the server writes the replay audit event and signs one download per archived
 * segment; the vault worker opens the key and every segment in order. The bucket must allow this console's address
 * (CORS) for the browser to read it.
 */
async function loadArchive(
  id: string,
  update: (next: ReplayLoad) => void,
  setHandle: (handle: string) => void,
  stopped: () => boolean,
) {
  const replay = await api<Replay>(`recordings/${encodeURIComponent(id)}/replay`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ source: "bucket" }),
    cache: "no-store",
  })
  const segments = replay.segments ?? []
  const opened = await recordingVault<{ handle: string }>({
    action: "recording-open",
    team_id: replay.team_id,
    recording_id: id,
    key_generation: replay.key_generation,
    viewer_key: replay.viewer_key,
    chain: replay.chain,
  })
  setHandle(opened.handle)
  const texts: string[] = []
  for (const [index, segment] of segments.entries()) {
    if (stopped()) return
    update({ phase: "loading", received: index, total: segments.length })
    let file: ArrayBuffer
    try {
      const response = await fetch(segment.url, { headers: segment.headers, cache: "no-store", redirect: "error" })
      if (!response.ok) throw new ApiError(response.status, "bucket_unavailable", `The team bucket answered ${response.status}.`)
      file = await readBounded(response, maxSegmentFile)
    } catch (error) {
      if (error instanceof ApiError) throw error
      throw new ApiError(0, "bucket_unreachable", "The browser couldn't read the team bucket. Its CORS settings must allow this console's address.")
    }
    const text = await recordingVault<{ text: string }>({ action: "recording-segment", handle: opened.handle, file: toBase64(new Uint8Array(file)) })
    texts.push(text.text)
  }
  if (!stopped()) update({ phase: "ready", cast: parseCast(texts.join("")), machineId: replay.machine_id })
}

/**
 * Loads one recording into memory: the server writes the replay audit event and answers with a single-use browser
 * ticket and the viewer's sealed key; the machine streams the ciphertext over the end-to-end channel; the vault
 * worker opens the key and every segment (checking their order and chain). Nothing is decrypted outside the worker.
 */
export function useRecordingReplay(id: string, attempt: number, enabled: boolean): ReplayLoad {
  const [load, setLoad] = useState<ReplayLoad>({ phase: "loading", received: 0, total: 0 })
  useEffect(() => {
    if (!enabled) return
    let stopped = false
    let leave = () => {}
    let handle = ""
    const update = (next: ReplayLoad) => !stopped && setLoad(next)
    // The machine's copy first; when the machine is gone or offline, the archive in the team bucket, if there is one.
    let archiveTried = false
    const fail = (error: unknown) => {
      leave()
      if (!machineGone(error) || archiveTried) return update({ phase: "failed", error })
      archiveTried = true
      void loadArchive(id, update, (value) => (handle = value), () => stopped).catch((archiveError) =>
        update({ phase: "failed", error: archiveError instanceof ApiError && ["bucket_not_configured", "recording_not_archived"].includes(archiveError.code) ? error : archiveError }),
      )
    }
    update({ phase: "loading", received: 0, total: 0 })
    void (async () => {
      const runtime = await loadBrowserTerminal()
      const identity = await runtime.createIdentity()
      if ("error" in identity) throw new Error(identity.message)
      const replay = await api<BrowserReplay>(`recordings/${encodeURIComponent(id)}/replay`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ browser_public_key_sha256: identity.public_key_sha256 }),
        cache: "no-store",
      })
      const opened = await recordingVault<{ handle: string }>({
        action: "recording-open",
        team_id: replay.team_id,
        recording_id: id,
        key_generation: replay.key_generation,
        viewer_key: replay.viewer_key,
        chain: replay.chain,
      })
      handle = opened.handle
      const pin = await verifyTicketKey(
        runtime,
        replay.owner_account_id,
        replay.root_public_key,
        replay.root_fingerprint,
        replay.root_key_id,
      )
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
          void runtime.recordingRead(connection, id).then((answer) => {
            if (!answer.result) return fail(new ApiError(0, answer.error ?? "recording_unavailable", answer.message ?? ""))
            if (answer.result.segments === 0) return fail(new Error("This recording is empty."))
            total = answer.result.bytes
            update({ phase: "loading", received, total })
          }, fail)
        else if (event.type === "output" && event.data && event.start_sequence) {
          try {
            received += event.data.byteLength
            update({ phase: "loading", received, total })
            for (const file of framer.push(Number(event.start_sequence), event.data))
              opening = opening.then(async () => {
                const opened = await recordingVault<{ text: string }>({ action: "recording-segment", handle, file: toBase64(file) })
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
              update({ phase: "ready", cast: parseCast(texts.join("")), machineId: replay.machine_id })
            })
            .catch(fail)
        else if (event.type === "state" && ["denied", "closed", "transport-error", "reconnecting"].includes(event.state ?? ""))
          fail(new ApiError(0, event.code ?? "connection_lost", event.message ?? "The connection to the machine was lost."))
      }
      const result = await runtime.connect(
        identity.id,
        {
          url: replay.stream_url,
          subprotocols: replay.subprotocols,
          owner_account_id: replay.owner_account_id,
          machine_id: replay.machine_id,
          root_key_id: pin.rootKeyID,
          root_public_key: pin.publicKey,
          root_fingerprint: pin.fingerprint,
          role: "recording",
          mode: "recording",
        },
        onEvent,
      )
      if (!result.id) throw new ApiError(0, result.error ?? "connection_failed", result.message ?? "The machine couldn't be reached.")
      connection = result.id
      leave = () => runtime.leave(result.id!)
      if (stopped) leave()
    })().catch(fail)
    return () => {
      stopped = true
      leave()
      if (handle) void vaultCrypto({ action: "recording-close", handle }).catch(() => undefined)
    }
  }, [id, attempt, enabled])
  return load
}
