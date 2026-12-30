"use client"

import { ArrowClockwiseIcon, ArrowLeftIcon, PencilSimpleIcon, TerminalIcon } from "@phosphor-icons/react"
import { useEffect, useState } from "react"
import { toast } from "sonner"
import { bodyText, bodyView } from "@/lib/inspector/body"
import { headerOf, pathOf, publicUrl, visitorOf, type ReplayEdit } from "@/lib/inspector/capture"
import { curlOf, shellNames, type Shell } from "@/lib/inspector/curl"
import type { Capture, OpenRequest } from "@/lib/inspector/feed"
import { CopyButton } from "@/components/copy-button"
import { errorToast } from "@/components/error-reference"
import { EditReplay } from "@/components/tunnels/inspector-edit"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { TextButton } from "@/components/text-button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/dropdown-menu"
import { ListTable } from "@/components/list-table"
import { copyText } from "@/lib/clipboard"
import { formatBytes } from "@/lib/format"
import { useNow } from "@/lib/use-now"
import { useTimeFormat } from "@/lib/use-time-format"

export type Replay = (id: string, edit?: ReplayEdit) => Promise<unknown>

const span = (from: string, to: string) => {
  const ms = Date.parse(to) - Date.parse(from)
  if (!Number.isFinite(ms) || ms < 0) return "—"
  if (ms < 1000) return `${ms} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)} s`
  const seconds = Math.round(ms / 1000)
  return `${Math.floor(seconds / 60)}m ${seconds % 60}s`
}

export const durationMs = (record: Capture) => Date.parse(record.finished_at) - Date.parse(record.started_at)

/** The capture's start time; `date` is `useTimeFormat().date`, so the first render is stable. */
function timeOf(record: Capture | OpenRequest, date: (iso: string, style: "seconds") => string) {
  return Number.isNaN(Date.parse(record.started_at)) ? "—" : date(record.started_at, "seconds")
}

/** What came back: the service's status, the 502 the visitor got when it didn't answer, or a private connection. */
function resultOf(record: Capture): { label: string; tone: string; why?: string } {
  const status = record.response_status
  if (status)
    return {
      label: String(status),
      tone: status >= 500 ? "text-destructive" : status >= 400 ? "text-warning" : "text-foreground",
    }
  if (record.error_code === "opaque_native_connection")
    return {
      label: "Private",
      tone: "text-muted-foreground",
      why: "A private connection is end-to-end encrypted, so only that it happened is recorded.",
    }
  return { label: "502", tone: "text-destructive", why: failures[record.error_code] ?? "The service didn’t answer." }
}

/** Why the service gave no answer (tunnelmanager.originHealthCode), in words. */
const failures: Record<string, string> = {
  origin_refused: "Nothing answers on the service’s address. Start it, then replay this request.",
  origin_timeout: "The service didn’t accept the connection in time.",
  origin_tls: "The service’s certificate wasn’t accepted.",
  origin_certificate_changed: "The service’s certificate changed.",
  origin_blocked: "Tunnels never open this address.",
  origin_unreachable: "The service can’t be reached.",
}

export const cells = "[&>td]:h-8 [&>td]:px-2 [&>td:first-child]:pl-3 [&>td:last-child]:pr-3"

/** One row of the request list. */
export function CaptureRow({
  record,
  selected,
  onSelect,
}: {
  record: Capture
  selected: boolean
  onSelect: () => void
}) {
  const time = useTimeFormat()
  const result = resultOf(record)
  return (
    <tr
      data-capture-id={record.id}
      aria-selected={selected}
      onClick={onSelect}
      className={`cursor-pointer ${cells} ${selected ? "bg-surface" : "hover:bg-surface/60"}`}
    >
      <td className="font-mono text-code font-medium">{record.method}</td>
      <td className="font-mono text-code" title={pathOf(record.url)}>
        <span className="flex min-w-0 items-center gap-2">
          {/* The row's keyboard way in; the row itself takes the click. */}
          <button
            type="button"
            className="min-w-0 truncate rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            {pathOf(record.url)}
          </button>
          {record.replay_of && (
            <Badge variant="outline" className="shrink-0 font-sans font-normal text-muted-foreground">
              Replay
            </Badge>
          )}
        </span>
      </td>
      <td className={`font-mono text-code ${result.tone}`}>{result.label}</td>
      <td className="hidden text-right text-muted-foreground md:table-cell">
        {record.response_bytes ? formatBytes(record.response_bytes) : "—"}
      </td>
      <td className="hidden text-right text-muted-foreground sm:table-cell">
        {span(record.started_at, record.finished_at)}
      </td>
      <td className="hidden text-right text-muted-foreground md:table-cell">{timeOf(record, time.date)}</td>
    </tr>
  )
}

/** A request the service is still answering. */
export function OpenRow({ request }: { request: OpenRequest }) {
  const now = useNow(1_000)
  const time = useTimeFormat()
  const seconds = Math.max(0, Math.round((now - Date.parse(request.started_at)) / 1000))
  return (
    <tr data-open-request={request.id} className={`text-muted-foreground ${cells}`}>
      <td className="font-mono text-code font-medium">{request.method}</td>
      <td className="truncate font-mono text-code">{pathOf(request.url)}</td>
      <td className="font-mono text-code" title="The service hasn’t finished answering">
        open
      </td>
      <td className="hidden md:table-cell" />
      <td className="hidden text-right sm:table-cell">{now ? `${seconds} s` : ""}</td>
      <td className="hidden text-right md:table-cell">{timeOf(request, time.date)}</td>
    </tr>
  )
}

const bodyStates: Record<string, string> = {
  unsupported: "Not shown: a WebSocket, gRPC or private connection.",
  truncated: "Not kept: too many requests ran at once.",
}

function Fields({ rows }: { rows: [string, string][] }) {
  return (
    <ListTable className="text-left font-mono [&_td]:text-code">
      <tbody className="divide-y divide-divider">
        {rows.map(([name, value], index) => (
          <tr key={`${name}-${index}`} className="[&>td]:py-1 [&>td]:align-top">
            <td className="w-[45%] pr-3 break-all text-muted-foreground sm:w-2/5">{name}</td>
            <td className="break-all">{value}</td>
          </tr>
        ))}
      </tbody>
    </ListTable>
  )
}

function Body({
  title,
  text = "",
  encoding,
  state,
  type,
  bytes,
  cut,
  machine,
}: {
  title: string
  text?: string
  encoding?: string
  state: string
  type: string
  bytes: number
  cut?: boolean
  machine: string
}) {
  const [raw, setRaw] = useState(false)
  const view = text ? bodyView(text, encoding, type, state === "complete") : {}
  const formatted = Boolean(view.text || view.fields || view.image)
  const { shown, note } = bodyText(text, encoding)
  const missing =
    bytes > 0
      ? (bodyStates[state] ?? (state === "dropped" ? "Not kept. Turn on Bodies to record them." : "Not kept."))
      : state === "unsupported"
        ? bodyStates.unsupported
        : "No body."
  return (
    <Section
      title={title}
      detail={[type.split(";")[0], bytes > 0 && formatBytes(bytes)].filter(Boolean).join(" · ")}
      actions={
        text && (
          <>
            {formatted && (
              <TextButton className="text-muted-foreground" onClick={() => setRaw(!raw)}>
                {raw ? "Formatted" : "Raw"}
              </TextButton>
            )}
            {!note && <CopyButton value={text} label={`Copy ${title.toLowerCase()}`} />}
          </>
        )
      }
    >
      {!text ? (
        <p className="text-sm text-muted-foreground">{missing}</p>
      ) : view.fields && !raw ? (
        <Fields rows={view.fields} />
      ) : view.image && !raw ? (
        // eslint-disable-next-line @next/next/no-img-element -- captured bytes, never a URL to optimize
        <img
          src={view.image}
          alt={title}
          className="max-h-96 max-w-full self-start rounded-md bg-surface object-contain"
        />
      ) : (
        <pre className="max-h-96 overflow-auto rounded-md bg-surface p-3 font-mono text-code break-all whitespace-pre-wrap">
          {(!raw && view.text) || shown}
        </pre>
      )}
      {view.problem && <p className="text-xs text-warning">{view.problem}</p>}
      {note && (raw || !view.image) && <p className="text-xs text-muted-foreground">{note}</p>}
      {text && state === "truncated" && !(cut && bytes <= 65_536) && (
        <p className="text-xs text-muted-foreground">
          The start of {formatBytes(bytes)}. {machine} keeps at most 64 KB of a body.
        </p>
      )}
    </Section>
  )
}

function Headers({
  title,
  headers,
  truncated,
}: {
  title: string
  headers: Record<string, string[]> | null
  truncated: boolean
}) {
  const rows = Object.entries(headers ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .flatMap(([name, values]) => values.map((value): [string, string] => [name, value]))
  return (
    <Section
      title={title}
      actions={
        rows.length > 0 && (
          <CopyButton
            value={rows.map(([name, value]) => `${name}: ${value}`).join("\n")}
            label={`Copy ${title.toLowerCase()}`}
          />
        )
      }
    >
      {rows.length ? <Fields rows={rows} /> : <p className="text-sm text-muted-foreground">No headers.</p>}
      {truncated && <p className="text-xs text-muted-foreground">Some headers were not captured (limit reached).</p>}
    </Section>
  )
}

function Section({
  title,
  detail,
  actions,
  children,
}: {
  title: string
  detail?: string
  actions?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-1.5">
      <div className="flex min-h-6 items-center gap-2 text-xs">
        <h3 className="shrink-0 font-medium text-muted-foreground">{title}</h3>
        {detail && <span className="min-w-0 truncate text-muted-foreground">{detail}</span>}
        <div className="ml-auto flex shrink-0 items-center">{actions}</div>
      </div>
      {children}
    </section>
  )
}

/** The shells to copy for, this system's first. Read when the menu opens, so only in the browser. */
const shells = (): Shell[] =>
  /^Win/i.test(navigator.platform) ? ["powershell", "cmd", "bash"] : ["bash", "powershell", "cmd"]

/** Request and response of one capture, exactly as captured, headers in full. */
export function CaptureDetail({
  record,
  machine,
  load,
  onReplay,
  onBack,
}: {
  record: Capture
  /** The machine that keeps it, named where a body was cut. */
  machine: string
  load: (id: string) => Promise<Capture>
  onReplay?: Replay
  /** Back to the list, where the list and the detail don't fit beside each other. */
  onBack: () => void
}) {
  const time = useTimeFormat()
  const [replaying, setReplaying] = useState(false)
  const [editing, setEditing] = useState(false)
  useEffect(() => {
    void load(record.id).catch(() => undefined)
  }, [load, record.id])

  const replay = async () => {
    if (!onReplay) return
    setReplaying(true)
    try {
      await onReplay(record.id)
      toast.success("Replayed")
    } catch (error) {
      errorToast("Replay failed", error)
    } finally {
      setReplaying(false)
    }
  }
  const curl = async (shell: Shell) => {
    const result = curlOf(record, shell)
    if ("refused" in result) toast.error("Can’t copy as curl", { description: result.refused })
    else if (await copyText(result.command)) toast.success("Copied as curl")
    else toast.error("Couldn’t copy")
  }

  const result = resultOf(record)
  const visitor = visitorOf(record)
  const query = [...new URLSearchParams(pathOf(record.url).split("?").slice(1).join("?"))]
  const opaque = record.error_code === "opaque_native_connection"
  const facts = [
    <span key="status" className={`font-mono text-code ${result.tone}`}>
      {result.label}
    </span>,
    span(record.started_at, record.finished_at),
    record.responded_at && `first byte ${span(record.started_at, record.responded_at)}`,
    record.response_bytes > 0 && formatBytes(record.response_bytes),
    timeOf(record, time.date),
    visitor && `from ${visitor}`,
  ].filter(Boolean)

  return (
    <div className="flex flex-col gap-4" data-capture-detail={record.id}>
      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" className="lg:hidden" onClick={onBack}>
            <ArrowLeftIcon data-icon="inline-start" />
            Requests
          </Button>
          {onReplay && !opaque && (
            <>
              <Button
                variant="outline"
                disabled={replaying || Boolean(record.replay_ineligible)}
                onClick={() => void replay()}
              >
                <ArrowClockwiseIcon />
                {replaying ? "Replaying…" : "Replay"}
              </Button>
              <Button variant="outline" disabled={Boolean(record.replay_ineligible)} onClick={() => setEditing(true)}>
                <PencilSimpleIcon />
                Edit and replay
              </Button>
            </>
          )}
          {!opaque && (
            <DropdownMenu>
              <DropdownMenuTrigger render={<Button variant="outline" />}>
                <TerminalIcon />
                Copy as curl
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start" className="w-max">
                {shells().map((shell) => (
                  <DropdownMenuItem key={shell} onClick={() => void curl(shell)}>
                    For {shell === "bash" ? "bash or zsh" : shellNames[shell]}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
        {onReplay && !opaque && record.replay_ineligible && (
          <p className="text-xs text-muted-foreground">
            Can’t replay: {replayReasons[record.replay_ineligible] ?? "this request wasn’t kept in full"}.
          </p>
        )}
        <p className="font-mono text-code break-all">
          <span className="font-medium">{record.method}</span> {publicUrl(record)}
          {record.url_truncated && <span className="text-muted-foreground"> (truncated)</span>}
        </p>
        <p
          className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-xs text-muted-foreground tabular-nums"
          data-capture-facts
        >
          {facts.map((fact, index) => (
            <span key={index}>{fact}</span>
          ))}
        </p>
        {result.why && <p className="text-sm">{result.why}</p>}
        {record.cut && <p className="text-sm">The answer was still running: this is what had arrived by then.</p>}
      </div>
      {!opaque && (
        <>
          {query.length > 0 && (
            <Section title="Query">
              <Fields rows={query} />
            </Section>
          )}
          <Headers title="Request headers" headers={record.request_headers} truncated={record.headers_truncated} />
          <Body
            title="Request body"
            text={record.request_body}
            encoding={record.request_body_encoding}
            state={record.request_body_state}
            type={headerOf(record.request_headers, "Content-Type")}
            bytes={record.request_bytes}
            machine={machine}
          />
          {record.response_status > 0 && (
            <>
              <Headers
                title="Response headers"
                headers={record.response_headers}
                truncated={record.headers_truncated}
              />
              <Body
                title="Response body"
                text={record.response_body}
                encoding={record.response_body_encoding}
                state={record.response_body_state}
                type={headerOf(record.response_headers, "Content-Type")}
                bytes={record.response_bytes}
                cut={record.cut}
                machine={machine}
              />
            </>
          )}
        </>
      )}
      {onReplay && editing && <EditReplay record={record} onReplay={onReplay} onClose={() => setEditing(false)} />}
    </div>
  )
}

/** Why a capture can't be replayed (cli/internal/inspector/capture.go), in words. */
const replayReasons: Record<string, string> = {
  raw_disabled: "Bodies was off when it arrived",
  raw_truncated: "its body was too large to keep",
  request_incomplete: "it never finished arriving",
  stream_unsupported: "WebSockets and gRPC can’t be replayed",
}
