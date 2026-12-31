"use client"

import {
  ArrowClockwiseIcon,
  ArrowLeftIcon,
  CopyIcon,
  DownloadSimpleIcon,
  PencilSimpleIcon,
  TerminalIcon,
} from "@phosphor-icons/react"
import { useEffect, useState } from "react"
import { toast } from "sonner"
import { headerOf, pathOf, publicUrl, visitorOf, type ReplayEdit } from "@/lib/inspector/capture"
import { curlOf, shellNames, type Shell } from "@/lib/inspector/curl"
import { draftOf, type Draft } from "@/lib/inspector/edit"
import type { Capture } from "@/lib/inspector/feed"
import { schemeOf } from "@/lib/inspector/signature"
import { Button } from "@/components/button"
import { CopyRow } from "@/components/copy-button"
import { errorToast } from "@/components/error-reference"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { RowMenuButton, type Entry } from "@/components/row-menus"
import { Body, Fields, Fold, Headers } from "@/components/tunnels/inspector-body"
import { Compare } from "@/components/tunnels/inspector-compare"
import { EditReplay } from "@/components/tunnels/inspector-edit"
import { resultOf, span } from "@/components/tunnels/inspector-result"
import { Signature, type Secrets } from "@/components/tunnels/inspector-signature"
import { copyText, copyWithToast } from "@/lib/clipboard"
import { formatBytes } from "@/lib/format"
import { useTimeFormat } from "@/lib/use-time-format"

export type Replay = (id: string, edit?: ReplayEdit) => Promise<unknown>
export type DetailTab = "response" | "request" | "compare"

/** The shells to copy for, this system's first. The menu that lists them opens only in the browser. */
const shells = (): Shell[] =>
  typeof navigator !== "undefined" && /^Win/i.test(navigator.platform)
    ? ["powershell", "cmd", "bash"]
    : ["bash", "powershell", "cmd"]

async function copyCurl(record: Capture, shell: Shell) {
  const result = curlOf(record, shell)
  if ("refused" in result) toast.error("Can’t copy as curl", { description: result.refused })
  else if (await copyText(result.command)) toast.success("Copied as curl")
  else toast.error("Couldn’t copy")
}

/** One request: what it was in two lines, then its answer, itself, and what a replay changed. */
export function CaptureDetail({
  record,
  pair,
  tab,
  onTab,
  draft,
  onDraft,
  secrets,
  onSecrets,
  machine,
  load,
  onReplay,
  onExport,
  onBack,
}: {
  record: Capture
  /** The two that Compare shows: a replay and the request it repeats. */
  pair?: { original: Capture; replay: Capture }
  tab: DetailTab
  onTab: (tab: DetailTab) => void
  /** The edit in progress, which takes the tabs' place. */
  draft?: Draft
  onDraft: (id: string, draft?: Draft) => void
  secrets: Secrets
  onSecrets: (secrets: Secrets) => void
  /** The machine that keeps it, named where a body was cut. */
  machine: string
  load: (id: string) => Promise<Capture>
  onReplay?: Replay
  onExport: (records: Capture[], secrets: boolean) => void
  /** Back to the list, where the list and the detail don't fit beside each other. */
  onBack: () => void
}) {
  const time = useTimeFormat()
  const [replaying, setReplaying] = useState("")
  useEffect(() => {
    void load(record.id).catch(() => undefined)
  }, [load, record.id])

  const replay = async () => {
    if (!onReplay) return
    setReplaying(record.id)
    try {
      await onReplay(record.id)
    } catch (error) {
      errorToast("Replay failed", error)
    } finally {
      setReplaying("")
    }
  }

  const result = resultOf(record)
  const opaque = record.error_code === "opaque_native_connection"
  const facts = [
    span(record.started_at, record.finished_at),
    record.responded_at && `first byte ${span(record.started_at, record.responded_at)}`,
    record.response_bytes > 0 && formatBytes(record.response_bytes),
    Number.isNaN(Date.parse(record.started_at)) ? "" : time.date(record.started_at, "seconds"),
  ].filter(Boolean)
  const menu: Entry[] = [
    {
      kind: "item",
      label: "Copy address",
      icon: CopyIcon,
      onSelect: () => void copyWithToast(publicUrl(record), "Address"),
    },
    ...(opaque
      ? []
      : [
          ...shells().map((shell): Entry => ({
            kind: "item",
            label: `Copy as curl for ${shell === "bash" ? "bash or zsh" : shellNames[shell]}`,
            icon: TerminalIcon,
            onSelect: () => void copyCurl(record, shell),
          })),
          { kind: "separator" } as const,
          ...exportEntries((secrets) => onExport([record], secrets)),
        ]),
  ]
  const head = (buttons: React.ReactNode) => (
    <div className="flex flex-col gap-2">
      <Button type="button" variant="outline" className="self-start lg:hidden" onClick={onBack}>
        <ArrowLeftIcon data-icon="inline-start" />
        Requests
      </Button>
      <div className="flex h-8 items-center gap-2">
        <h2 className="min-w-0 flex-1 truncate font-mono text-code font-medium" title={publicUrl(record)}>
          <span className={result.tone}>{result.label}</span> {record.method} {pathOf(record.url)}
        </h2>
        {buttons}
      </div>
      <p
        className="flex gap-x-4 overflow-hidden text-xs whitespace-nowrap text-muted-foreground tabular-nums"
        data-capture-facts
      >
        {facts.map((fact, index) => (
          <span key={index}>{fact}</span>
        ))}
      </p>
    </div>
  )
  const shell = "flex min-w-0 flex-col gap-3"

  if (draft && onReplay)
    return (
      <div className={shell} data-capture-detail={record.id}>
        <EditReplay
          key={record.id}
          draft={draft}
          onDraft={(next) => onDraft(record.id, next)}
          onReplay={onReplay}
          secrets={secrets}
          onSecrets={onSecrets}
          head={head}
        />
      </div>
    )

  const scheme = schemeOf(record.request_headers)
  const visitor = visitorOf(record)
  const query = [...new URLSearchParams(pathOf(record.url).split("?").slice(1).join("?"))]
  return (
    <div className={shell} data-capture-detail={record.id}>
      {head(
        <>
          {onReplay && !opaque && (
            <>
              <Button
                variant="outline"
                disabled={Boolean(record.replay_ineligible)}
                onClick={() => onDraft(record.id, draftOf(record))}
              >
                <PencilSimpleIcon data-icon="inline-start" className="max-sm:hidden" />
                Edit
              </Button>
              <Button disabled={Boolean(replaying || record.replay_ineligible)} onClick={() => void replay()}>
                <ArrowClockwiseIcon data-icon="inline-start" className="max-sm:hidden" />
                {replaying === record.id ? "Replaying…" : "Replay"}
              </Button>
            </>
          )}
          <RowMenuButton label="More for this request" entries={menu} />
        </>,
      )}
      {onReplay && !opaque && record.replay_ineligible && (
        <p className="text-xs text-muted-foreground">
          Can’t replay: {replayReasons[record.replay_ineligible] ?? "this request wasn’t kept in full"}.
        </p>
      )}
      {opaque ? (
        <p className="text-sm">{result.why}</p>
      ) : (
        <>
          <PageTabs
            id="request"
            label="Request"
            tabs={[
              { id: "response", title: "Response" },
              { id: "request", title: "Request" },
              { id: "compare", title: "Compare" },
            ]}
            value={tab}
            onChange={onTab}
          />
          <div {...tabPanelProps(tab, "request")} className="flex min-w-0 flex-col gap-2">
            {tab === "response" && (
              <>
                {result.why && <p className="text-sm">{result.why}</p>}
                {record.cut && (
                  <p className="text-sm">The answer was still running: this is what had arrived by then.</p>
                )}
                {record.response_status > 0 && (
                  <>
                    <Body
                      id={record.id}
                      title="Response body"
                      text={record.response_body}
                      encoding={record.response_body_encoding}
                      state={record.response_body_state}
                      type={headerOf(record.response_headers, "Content-Type")}
                      bytes={record.response_bytes}
                      cut={record.cut}
                      machine={machine}
                    />
                    <Headers headers={record.response_headers} truncated={record.headers_truncated} open />
                  </>
                )}
              </>
            )}
            {tab === "request" && (
              <>
                <Body
                  id={record.id}
                  title="Request body"
                  text={record.request_body}
                  encoding={record.request_body_encoding}
                  state={record.request_body_state}
                  type={headerOf(record.request_headers, "Content-Type")}
                  bytes={record.request_bytes}
                  machine={machine}
                />
                <Headers headers={record.request_headers} truncated={record.headers_truncated} />
                {scheme && (
                  <Signature
                    key={`${record.id} ${scheme}`}
                    record={record}
                    scheme={scheme}
                    secrets={secrets}
                    onSecrets={onSecrets}
                  />
                )}
                <Fold title="Address" detail={visitor && `asked from ${visitor}`}>
                  <CopyRow value={publicUrl(record)} className="font-mono text-code" />
                  {record.url_truncated && (
                    <p className="text-xs text-muted-foreground">Only the start of the address was kept.</p>
                  )}
                  {query.length > 0 && <Fields rows={query} />}
                </Fold>
              </>
            )}
            {tab === "compare" &&
              (pair ? (
                <Compare key={`${pair.original.id} ${pair.replay.id}`} {...pair} />
              ) : (
                <p className="py-2 text-sm text-muted-foreground">
                  {record.replay_of ? "The request it repeats is no longer kept." : "Replay it to see what changes."}
                </p>
              ))}
          </div>
        </>
      )}
    </div>
  )
}

/** The two ways to export, the safe one first. */
export const exportEntries = (run: (secrets: boolean) => void): Entry[] => [
  { kind: "item", label: "Export as HAR", icon: DownloadSimpleIcon, onSelect: () => run(false) },
  { kind: "item", label: "Export as HAR with secrets", icon: DownloadSimpleIcon, onSelect: () => run(true) },
]

/** Why a capture can't be replayed (cli/internal/inspector/capture.go), in words. */
const replayReasons: Record<string, string> = {
  raw_disabled: "Bodies was off when it arrived",
  raw_truncated: "its body was too large to keep",
  request_incomplete: "it never finished arriving",
  stream_unsupported: "WebSockets and gRPC can’t be replayed",
}
