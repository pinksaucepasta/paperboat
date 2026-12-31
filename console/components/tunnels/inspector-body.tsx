"use client"

import { CaretRightIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useMemo, useState } from "react"
import { bodyText, bodyView } from "@/lib/inspector/body"
import type { CodeLang } from "@/components/code-view"
import { CopyButton } from "@/components/copy-button"
import { TextButton } from "@/components/text-button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { useKeptHeight } from "@/components/kept"
import { Skeleton } from "@/components/ui/skeleton"
import { ListTable } from "@/components/list-table"
import { formatBytes } from "@/lib/format"
import { orReload } from "@/lib/load-later"

/** The page fetches it before the first request is opened. */
export const loadJsonTree = () => import("@/components/tunnels/inspector-json")
const JsonTree = dynamic(orReload(loadJsonTree), { ssr: false, loading: () => <LoadingTree /> })

function LoadingTree() {
  const [, height = 96] = useKeptHeight("tree", false)
  return <Skeleton className="w-full" style={{ height }} />
}

const bodyStates: Record<string, string> = {
  unsupported: "Not shown: a WebSocket, gRPC or private connection.",
  truncated: "Not kept: too many requests ran at once.",
}

/** A part that folds away, with what it holds beside its name. */
export function Fold({
  title,
  detail,
  open,
  actions,
  children,
}: {
  title: string
  detail?: React.ReactNode
  /** Open to begin with. */
  open?: boolean
  actions?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <Collapsible defaultOpen={open} className="border-b border-divider">
      <div className="flex h-9 items-center gap-2 text-sm">
        <CollapsibleTrigger className="group/fold flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30">
          <CaretRightIcon
            weight="fill"
            aria-hidden
            className="size-3 shrink-0 text-muted-foreground group-data-panel-open/fold:rotate-90"
          />
          <span className="shrink-0 font-medium">{title}</span>
          <span className="min-w-0 truncate text-muted-foreground tabular-nums">{detail}</span>
        </CollapsibleTrigger>
        {actions}
      </div>
      <CollapsibleContent className="pb-3">{children}</CollapsibleContent>
    </Collapsible>
  )
}

export function Fields({ rows }: { rows: [string, string][] }) {
  return (
    <ListTable className="text-left font-mono [&_td]:text-code">
      <tbody className="divide-y divide-divider">
        {rows.map(([name, value], index) => (
          <tr key={`${name}-${index}`} className="[&>td]:py-1 [&>td]:align-top">
            <td className="w-[45%] pr-3 wrap-anywhere text-muted-foreground sm:w-1/3">{name}</td>
            <td className="wrap-anywhere">{value}</td>
          </tr>
        ))}
      </tbody>
    </ListTable>
  )
}

export function Headers({
  headers,
  truncated,
  open,
}: {
  headers: Record<string, string[]> | null
  truncated: boolean
  open?: boolean
}) {
  const rows = Object.entries(headers ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .flatMap(([name, values]) => values.map((value): [string, string] => [name, value]))
  return (
    <Fold
      title="Headers"
      detail={rows.length}
      open={open}
      actions={
        rows.length > 0 && (
          <CopyButton value={rows.map(([name, value]) => `${name}: ${value}`).join("\n")} label="Copy headers" />
        )
      }
    >
      {rows.length ? <Fields rows={rows} /> : <p className="text-sm text-muted-foreground">No headers.</p>}
      {truncated && (
        <p className="pt-1.5 text-xs text-muted-foreground">Some headers weren’t kept: there were too many.</p>
      )}
    </Fold>
  )
}

const plain =
  "max-h-[60vh] overflow-auto rounded-md bg-surface p-3 font-mono text-xs leading-5 break-all whitespace-pre-wrap"

/** The grammar for a Content-Type; none for what has no colours to show. */
function langOf(contentType: string): CodeLang {
  const type = contentType.split(";")[0].trim().toLowerCase()
  if (/^application\/json$|\+json$/.test(type)) return "jsonc"
  if (/^text\/html$|\/xhtml\+xml$/.test(type)) return "html"
  if (/\/xml$|\+xml$/.test(type)) return "xml"
  if (type === "text/css") return "css"
  if (/\/(x-)?javascript$/.test(type)) return "javascript"
  return /\/(x-)?yaml$/.test(type) ? "yaml" : "text"
}

/** Colouring a longer text would hold the page up. */
const MAX_COLOURED = 200_000

/** Text in its grammar's colours; without them until they arrive, and when they don't. */
export function Code({ text, lang }: { text: string; lang: CodeLang }) {
  const view = useQuery({
    queryKey: ["code-view", lang],
    queryFn: async () => {
      const code = await import("@/components/code-view")
      await code.loadCode(lang)
      return code.CodeText
    },
    enabled: lang !== "text" && text.length <= MAX_COLOURED,
    staleTime: Infinity,
    retry: false,
  })
  const Coloured = text.length <= MAX_COLOURED && lang !== "text" ? view.data : undefined
  return Coloured ? (
    <div className="overflow-hidden rounded-md bg-surface">
      <Coloured text={text} lang={lang} />
    </div>
  ) : (
    <pre className={plain}>{text}</pre>
  )
}

/** One body: what it is, then the body itself, or why there is none. */
export function Body({
  id,
  title,
  text = "",
  encoding,
  state,
  type,
  bytes,
  cut,
  machine,
}: {
  /** The request it belongs to: another one starts unfolded again. */
  id: string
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
  const view = useMemo(
    () => (text ? bodyView(text, encoding, type, state === "complete") : {}),
    [text, encoding, type, state],
  )
  const { shown, note } = useMemo(() => bodyText(text, encoding), [text, encoding])
  const formatted = Boolean(view.text || view.fields || view.image)
  const missing =
    bytes > 0
      ? (bodyStates[state] ?? (state === "dropped" ? "Not kept. Turn on Bodies to record them." : "Not kept."))
      : state === "unsupported"
        ? bodyStates.unsupported
        : "No body."
  return (
    <section aria-label={title} className="flex flex-col gap-1.5">
      <div className="flex h-8 items-center gap-3 text-sm text-muted-foreground">
        <span className="min-w-0 flex-1 truncate">
          {text ? [type.split(";")[0], formatBytes(bytes)].filter(Boolean).join(", ") : missing}
        </span>
        {formatted && (
          <TextButton
            aria-pressed={raw}
            className="hover:text-foreground aria-pressed:text-foreground"
            onClick={() => setRaw(!raw)}
          >
            Raw
          </TextButton>
        )}
        {text && !note && <CopyButton value={text} label={`Copy ${title.toLowerCase()}`} />}
      </div>
      {!text ? null : raw ? (
        <pre className={plain}>{shown}</pre>
      ) : view.tree ? (
        <JsonTree key={`${id} ${title}`} data={view.tree} label={title} />
      ) : view.fields ? (
        <Fields rows={view.fields} />
      ) : view.image ? (
        // eslint-disable-next-line @next/next/no-img-element -- captured bytes, never a URL to optimize
        <img
          src={view.image}
          alt={title}
          className="max-h-96 max-w-full self-start rounded-md bg-surface object-contain"
        />
      ) : (
        <Code text={view.text ?? shown} lang={encoding === "base64" ? "text" : langOf(type)} />
      )}
      {view.problem && <p className="text-xs text-warning">{view.problem}</p>}
      {note && (raw || !view.image) && <p className="text-xs text-muted-foreground">{note}</p>}
      {text && state === "truncated" && !(cut && bytes <= 65_536) && (
        <p className="text-xs text-muted-foreground">
          The start of {formatBytes(bytes)}. {machine} keeps at most 64 KB of a body.
        </p>
      )}
    </section>
  )
}
