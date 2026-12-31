"use client"

import { memo, useEffect, useRef } from "react"
import { pathOf } from "@/lib/inspector/capture"
import type { Capture, OpenRequest } from "@/lib/inspector/feed"
import { resultOf, span } from "@/components/tunnels/inspector-result"
import { ListTable } from "@/components/list-table"
import { TextSkeleton } from "@/components/skeletons"
import { useNow } from "@/lib/use-now"

const cells =
  "[&>td]:h-8 [&>td]:px-2 [&>td:first-child]:pl-3 [&>td:first-child]:pr-0 [&>td:last-child]:pr-3 font-mono text-code"

/** A path on one line, shortened before its end: that is where paths of one service differ. */
function Path({ lead, path = "" }: { lead?: React.ReactNode; path?: string }) {
  return (
    <span className="flex min-w-0">
      <span className="truncate">
        {lead}
        {path.slice(0, -8)}
      </span>
      <span className="shrink-0">{path.slice(-8)}</span>
    </span>
  )
}

/** One request; a replay under its original says what it is instead of the path they share. */
const CaptureRow = memo(function CaptureRow({
  record,
  under,
  edited,
  selected,
  onSelect,
}: {
  record: Capture
  under: boolean
  /** The replay went to another path than its original. */
  edited: boolean
  selected: boolean
  onSelect: (id: string) => void
}) {
  const result = resultOf(record)
  const path = pathOf(record.url)
  const took = span(record.started_at, record.finished_at)
  return (
    <tr
      data-capture-id={record.id}
      data-selected={selected || undefined}
      onClick={() => onSelect(record.id)}
      className={`cursor-pointer ${cells} ${selected ? "bg-brand/10 dark:bg-brand/25" : "hover:bg-surface/60"}`}
    >
      <td className={`truncate text-muted-foreground ${under ? "pl-6!" : ""}`}>{record.method}</td>
      <td title={path}>
        {/* The row's keyboard way in; the row itself takes the click. */}
        <button
          type="button"
          aria-current={selected || undefined}
          aria-label={`${record.replay_of ? "Replay, " : ""}${record.method} ${path}, ${result.label}, ${took}`}
          className="block max-w-full rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          <Path
            lead={record.replay_of && <span className={under && !edited ? "" : "text-muted-foreground"}>Replay </span>}
            path={!under || edited ? path : undefined}
          />
        </button>
      </td>
      <td className="truncate text-right text-xs text-muted-foreground max-sm:hidden">{took}</td>
      <td className={`text-right font-medium ${result.tone}`} title={result.label}>
        {result.label}
      </td>
    </tr>
  )
})

/** A request the service is still answering. */
function OpenRow({ request }: { request: OpenRequest }) {
  const now = useNow(1_000)
  const seconds = Math.max(0, Math.round((now - Date.parse(request.started_at)) / 1000))
  return (
    <tr data-open-request={request.id} className={`text-muted-foreground ${cells}`}>
      <td className="truncate">{request.method}</td>
      <td title={pathOf(request.url)}>
        <Path path={pathOf(request.url)} />
      </td>
      <td className="truncate text-right text-xs max-sm:hidden">{now ? `${seconds} s` : ""}</td>
      <td className="text-right" title="The service hasn’t finished answering">
        open
      </td>
    </tr>
  )
}

const columns = (
  <colgroup>
    <col className="w-18" />
    <col />
    <col className="w-17 max-sm:hidden" />
    <col className="w-16" />
  </colgroup>
)

/** The list while it loads. */
export function LoadingCaptures({ rows }: { rows: number }) {
  return (
    <ListTable>
      {columns}
      <tbody className="divide-y divide-divider border-b border-divider">
        {Array.from({ length: rows }, (_, row) => (
          <tr key={row} className={cells}>
            <td>
              <TextSkeleton line="" className="w-10" />
            </td>
            <td>
              <TextSkeleton line="" className="w-40" />
            </td>
            <td className="max-sm:hidden">
              <TextSkeleton line="justify-end" className="w-10" />
            </td>
            <td>
              <TextSkeleton line="justify-end" className="w-8" />
            </td>
          </tr>
        ))}
      </tbody>
    </ListTable>
  )
}

/** The requests, one line each. Up and Down move through them, Home and End to the ends. */
export function CaptureList({
  open,
  rows,
  selected,
  onSelect,
}: {
  open: OpenRequest[]
  rows: { record: Capture; original?: Capture }[]
  selected?: string
  onSelect: (id: string) => void
}) {
  const list = useRef<HTMLTableSectionElement>(null)
  // A replay opens by itself, beside an original that may be far down.
  useEffect(() => {
    list.current?.querySelector("[data-selected]")?.scrollIntoView({ block: "nearest" })
  }, [selected])
  const move = (event: React.KeyboardEvent) => {
    const buttons = [...(list.current?.querySelectorAll<HTMLElement>("[data-capture-id] button") ?? [])]
    const at = buttons.indexOf(document.activeElement as HTMLElement)
    const to = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: buttons.length - 1 }[event.key]
    if (to === undefined || at < 0) return
    event.preventDefault()
    const next = buttons[Math.min(Math.max(to, 0), buttons.length - 1)]
    next.focus()
    onSelect(next.closest("[data-capture-id]")!.getAttribute("data-capture-id")!)
  }
  return (
    <>
      <ListTable className="tabular-nums" aria-label="Requests" data-inspector-list>
        {columns}
        <thead className="sr-only">
          <tr>
            <th>Method</th>
            <th>Path</th>
            <th className="max-sm:hidden">Duration</th>
            <th>Status</th>
          </tr>
        </thead>
        <tbody ref={list} onKeyDown={move} className="divide-y divide-divider border-b border-divider">
          {open.map((request) => (
            <OpenRow key={request.id} request={request} />
          ))}
          {rows.map(({ record, original }) => (
            <CaptureRow
              key={record.id}
              record={record}
              under={Boolean(original)}
              edited={Boolean(original && pathOf(original.url) !== pathOf(record.url))}
              selected={record.id === selected}
              onSelect={onSelect}
            />
          ))}
        </tbody>
      </ListTable>
      {rows.length === 0 && open.length === 0 && (
        <p className="py-12 text-center text-sm text-muted-foreground">No requests match</p>
      )}
    </>
  )
}
