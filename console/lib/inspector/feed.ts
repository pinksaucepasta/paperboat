"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { idempotencyKey } from "@/lib/api"
import type { ReplayEdit } from "@/lib/inspector/capture"
import { InspectorError, type InspectorScope, type useInspectorChannel } from "@/lib/inspector/channel"

/** One capture as the daemon's inspector API sends it (`inspectorapi.recordWire`). */
export type Capture = {
  id: string
  method: string
  url: string
  url_truncated: boolean
  request_headers: Record<string, string[]> | null
  response_headers: Record<string, string[]> | null
  headers_truncated: boolean
  request_body?: string
  request_body_encoding?: string
  request_body_state: string
  response_body?: string
  response_body_encoding?: string
  response_body_state: string
  response_status: number
  error_code: string
  state: string
  replay_ineligible?: string
  /** The capture this record replayed; set by the machine. */
  replay_of?: string
  /** The whole bodies' sizes, however much of them was kept. */
  request_bytes: number
  response_bytes: number
  started_at: string
  /** When the service's response headers arrived; absent when it never answered. */
  responded_at?: string
  finished_at: string
  /** The answer was still running when it was recorded, so `finished_at` is not its end. */
  cut?: boolean
}

/** A request the service is still answering. */
export type OpenRequest = { id: string; method: string; url: string; started_at: string }

type Page = {
  records: Capture[]
  next_cursor: string
  open: OpenRequest[]
  /** Requests forwarded but not captured because too many ran at once. */
  missed: number
  enabled: boolean
  bodies: boolean
  raw: boolean
}
/** `loaded`: the new record is in the list. */
type Replay = { replay_record_id?: string; loaded?: boolean; response_status?: number; code?: string }

/** "on"/"off" come from the machine with each page; "unknown" until the first one. */
export type CaptureState = "unknown" | "on" | "off"

type Channel = ReturnType<typeof useInspectorChannel>

const MAX_KEPT = 500

const kind = "tunnel" // the only kind of resource the inspector has

/**
 * The live request list. Polls the daemon every second while the tab is visible and not paused,
 * from the last record seen (the daemon lists oldest first and the cursor is a record id), and
 * keys records by id, so reconnects and overlapping polls never duplicate a row.
 */
export function useCaptureFeed(channel: Channel, { resource, route }: InspectorScope, paused: boolean) {
  const [records, setRecords] = useState<Map<string, Capture>>(() => new Map())
  const [capture, setCapture] = useState<CaptureState>("unknown")
  const [bodies, setBodies] = useState(false)
  const [open, setOpen] = useState<OpenRequest[]>([])
  const [missed, setMissed] = useState(0)
  const cursor = useRef("")
  const busy = useRef(false)
  // Read after each await: a page that lands after Pause is dropped without moving the cursor,
  // so the list holds still and Resume fetches it again.
  const held = useRef(paused)
  useEffect(() => {
    held.current = paused
  }, [paused])
  const { request, phase } = channel

  const merge = useCallback((page: Capture[]) => {
    setRecords((current) => {
      const next = new Map(current)
      for (const record of page) next.set(record.id, record)
      // Bounded: the machine keeps 500 per route; drop the oldest beyond that here too.
      while (next.size > MAX_KEPT) next.delete(next.keys().next().value!)
      return next
    })
  }, [])

  const poll = useCallback(async () => {
    if (busy.current || held.current) return
    busy.current = true
    try {
      for (let pages = 0; pages < 10; pages++) {
        const page = (await request("inspect", "GET", "/v1/inspector/records", {
          kind,
          resource,
          route,
          cursor: cursor.current,
          limit: "100",
        })) as Page
        if (held.current) break
        setCapture(page.enabled ? "on" : "off")
        // Replay needs the exact request too, so the switch stands for both.
        setBodies(page.bodies && page.raw)
        setOpen((current) => (current.length || page.open.length ? page.open : current))
        setMissed(page.missed)
        if (page.records.length) {
          cursor.current = page.records[page.records.length - 1].id
          merge(page.records)
        }
        if (!page.next_cursor) break
      }
    } catch (error) {
      // Channel failures show as the channel's phase; the next tick retries.
      if (!(error instanceof InspectorError)) return
      if (error.code === "inspector_not_enabled") setCapture("off")
      // The cursor record is gone (pushed out, or the machine restarted): start over. The rows stay; ids keep them unique.
      if (error.code === "invalid_inspector_request") cursor.current = ""
    } finally {
      busy.current = false
    }
  }, [merge, request, resource, route])

  useEffect(() => {
    if (phase !== "ready" || paused) return
    let timer = 0
    const tick = () => {
      if (document.visibilityState === "visible") void poll()
    }
    tick()
    timer = window.setInterval(tick, 1_000)
    document.addEventListener("visibilitychange", tick)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener("visibilitychange", tick)
    }
  }, [phase, paused, poll])

  /** The full record (bodies may have finished after the list saw it). */
  const load = useCallback(
    async (id: string) => {
      const record = (await request("inspect", "GET", `/v1/inspector/records/${encodeURIComponent(id)}`, {
        kind,
        resource,
        route,
      })) as Capture
      setRecords((current) => (current.has(id) ? new Map(current).set(id, record) : current))
      return record
    },
    [request, resource, route],
  )

  const setPolicy = useCallback(
    async (enabled: boolean, withBodies: boolean) => {
      await request("replay", "PUT", "/v1/inspector/policy", undefined, {
        resource_kind: kind,
        resource_id: resource,
        route_id: route,
        enabled,
        capture_request_body: withBodies,
        capture_response_body: withBodies,
        // Replay needs the raw request kept on the machine, so it rides with bodies.
        capture_raw: withBodies,
      })
      setCapture(enabled ? "on" : "off")
      setBodies(withBodies)
      if (enabled) void poll()
    },
    [poll, request, resource, route],
  )

  /** Purging drops the daemon's policy with the captures; capture that was on stays on. */
  const clear = useCallback(async () => {
    await request("replay", "DELETE", "/v1/inspector/records", { kind, resource, route })
    cursor.current = ""
    setRecords(new Map())
    if (capture === "on") await setPolicy(true, bodies)
  }, [bodies, capture, request, resource, route, setPolicy])

  const replay = useCallback(
    async (captureId: string, edit?: ReplayEdit) => {
      const result = (await request("replay", "POST", "/v1/inspector/replay", undefined, {
        resource_kind: kind,
        resource_id: resource,
        route_id: route,
        capture_id: captureId,
        idempotency_key: idempotencyKey(),
        edit,
      })) as Replay
      // The page shows the new record at once; a poll already running may not carry it.
      if (result.replay_record_id)
        await request("inspect", "GET", `/v1/inspector/records/${encodeURIComponent(result.replay_record_id)}`, {
          kind,
          resource,
          route,
        }).then(
          (record) => {
            merge([record as Capture])
            result.loaded = true
          },
          // It ran, and the next poll brings it.
          () => {},
        )
      return result
    },
    [merge, request, resource, route],
  )

  const list = useMemo(() => [...records.values()].reverse(), [records])
  return { records: list, open, missed, capture, bodies, load, setPolicy, clear, replay }
}
