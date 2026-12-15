import type { ErrorEvent, EventHint, TransactionEvent } from "@sentry/core"
import { errorReference } from "@/lib/error-reference"

/**
 * What leaves the console in an error event, as an allowlist: the error's type, a scrubbed and bounded message, the
 * stack (file paths without origin, query or directory) and the ids support quotes. The message is kept only for the
 * console's own errors (ApiError and its kin, whose sentences it or the control plane wrote); any other error's text can
 * embed data (a JSON parse error quotes its input), so only its type is sent, as the CLI does. Everything else the SDK collects
 * (user, request and its URL and headers, breadcrumbs, extra data, component names, source lines, local variables) is
 * dropped, because it can hold terminal contents, ENV values, file names, join codes, emails or tokens
 * (mirrors cli/internal/diagnostics, which never sends an error's text at all).
 */
const keptContexts = ["browser", "os", "runtime"] as const
const keptTags = ["support_reference", "request_id", "digest", "runtime", "site", "cause_code"] as const
const maxMessage = 200

const idPrefix = /^(support|request)_/
const patterns: [RegExp, string][] = [
  [/https?:\/\/[^\s"'<>)]+/gi, "[url]"],
  [/[\w.+-]+@[\w-]+(?:\.[\w-]+)+/g, "[email]"],
  [/(?:[A-Za-z]:\\|\/)(?:[^\s"'<>/\\]+[/\\])+[^\s"'<>/\\]*/g, "[path]"],
  [/\b[\w-]+\.(?:[A-Za-z]{1,6})\b/g, "[file]"],
  [/\b(?:Bearer|Basic)\s+\S+/gi, "[token]"],
]

/** A message with URLs, emails, paths, file names and token- or code-like words replaced; ids support quotes stay. */
export function scrubText(text: string): string {
  let out = text
  for (const [pattern, replacement] of patterns)
    out = out.replace(pattern, (match) => (idPrefix.test(match) ? match : replacement))
  out = out.replace(/[A-Za-z0-9_+/=-]{6,}/g, (word) => {
    if (idPrefix.test(word)) return word
    // Long runs are tokens or keys; shorter ones with a digit are join codes or ids.
    return word.length >= 20 || (/\d/.test(word) && /[A-Za-z]/.test(word)) || /^\d{6,}$/.test(word) ? "[id]" : word
  })
  return out.length > maxMessage ? `${out.slice(0, maxMessage)}…` : out
}

/** A stack frame's file as the source map needs it: its path under the app, never the origin, query or host directory. */
export function scrubFile(file: string | undefined): string | undefined {
  if (!file) return undefined
  const bare = file.replace(/^[a-z][a-z0-9+.-]*:\/\/[^/]*/i, "").replace(/[?#].*$/, "")
  const next = bare.search(/(?:^|\/)(?:_next|\.next[\w-]*)\//)
  const tail = next >= 0 ? bare.slice(next).replace(/^\//, "") : bare.split(/[/\\]/).pop()
  return tail || undefined
}

type Frame = NonNullable<NonNullable<NonNullable<ErrorEvent["exception"]>["values"]>[number]["stacktrace"]>["frames"]

const frames = (list: Frame): Frame =>
  list?.map((frame) => ({
    filename: scrubFile(frame.filename),
    function: frame.function,
    lineno: frame.lineno,
    colno: frame.colno,
    in_app: frame.in_app,
    debug_id: frame.debug_id,
  }))

/** The console's own error sentences (ApiError, DeletionError) carry a string `code`; no engine error does. */
/** Node system errors (ECONNREFUSED, ENOTFOUND) carry an upper-case `code` and a message with hosts and addresses: not authored. */
const authored = (error: unknown) => /^[a-z][a-z0-9_]*$/.test(String((error as { code?: unknown } | undefined)?.code ?? ""))

/** The SDK's beforeSend: returns a fresh event holding only what is listed above, tagged with the error's reference. */
export function maskEvent(event: ErrorEvent, hint?: EventHint): ErrorEvent {
  const cause = hint?.originalException
  const tags: Record<string, string> = {}
  for (const key of keptTags) if (typeof event.tags?.[key] === "string") tags[key] = event.tags[key] as string
  tags.support_reference ??= errorReference(cause)
  const digest = (cause as { digest?: unknown } | undefined)?.digest
  if (typeof digest === "string" && /^[\w-]{1,64}$/.test(digest)) tags.digest ??= digest
  const requestId = (cause as { requestId?: unknown } | undefined)?.requestId
  if (typeof requestId === "string" && /^[A-Za-z0-9_.:-]{1,128}$/.test(requestId)) tags.request_id ??= requestId
  const contexts: NonNullable<ErrorEvent["contexts"]> = {}
  for (const key of keptContexts) {
    const value = event.contexts?.[key]
    if (value) contexts[key] = value
  }
  return {
    event_id: event.event_id,
    timestamp: event.timestamp,
    platform: event.platform,
    level: event.level,
    release: event.release,
    environment: event.environment,
    sdk: event.sdk,
    debug_meta: event.debug_meta,
    type: event.type,
    exception: event.exception && {
      values: event.exception.values?.map((value) => ({
        type: value.type,
        value: value.value !== undefined && authored(cause) ? scrubText(value.value) : undefined,
        mechanism: value.mechanism && { type: value.mechanism.type, handled: value.mechanism.handled },
        stacktrace: value.stacktrace && { frames: frames(value.stacktrace.frames) },
      })),
    },
    tags,
    contexts,
  }
}

/** A route pattern's segments: lower-case words, Next's `[param]`, `:param`, `*`. Anything else (an id, a name) is `[id]`. */
const routeSegment = /^(?:[a-z][a-z0-9_-]{0,40}|\[[.\w-]{1,40}\]|:\w{1,40}|\*)$/

/** The transaction's name: its route pattern (`GET /machines/[id]`); a name taken from the raw URL is not sent at all. */
export function routeName(name: string | undefined, source?: string): string | undefined {
  if (!name) return undefined
  if (source === "url") return "[unparameterized url]"
  const space = /^[A-Z]+ /.test(name) ? name.indexOf(" ") : -1
  const path = name.slice(space + 1).replace(/[?#].*$/, "")
  const clean = path
    .split("/")
    .map((part) => (part === "" || routeSegment.test(part) ? part : "[id]"))
    .join("/")
    .slice(0, 200)
  return space > 0 ? `${name.slice(0, space)} ${clean}` : clean
}

/** The SDK's beforeSendTransaction: the route name, ids, operation names, status and timings; never span descriptions or data (URLs, queries, headers). */
export function maskTransaction(event: TransactionEvent): TransactionEvent {
  const trace = event.contexts?.trace
  const contexts: NonNullable<TransactionEvent["contexts"]> = {}
  for (const key of keptContexts) {
    const value = event.contexts?.[key]
    if (value) contexts[key] = value
  }
  if (trace)
    contexts.trace = {
      trace_id: trace.trace_id,
      span_id: trace.span_id,
      parent_span_id: trace.parent_span_id,
      op: trace.op,
      status: trace.status,
      origin: trace.origin,
    }
  return {
    event_id: event.event_id,
    timestamp: event.timestamp,
    start_timestamp: event.start_timestamp,
    platform: event.platform,
    release: event.release,
    environment: event.environment,
    sdk: event.sdk,
    debug_meta: event.debug_meta,
    type: "transaction",
    transaction: routeName(event.transaction, event.transaction_info?.source),
    transaction_info: { source: "route" },
    contexts,
    spans: event.spans?.slice(0, 64).map((span) => ({
      span_id: span.span_id,
      parent_span_id: span.parent_span_id,
      trace_id: span.trace_id,
      op: span.op,
      status: span.status,
      origin: span.origin,
      start_timestamp: span.start_timestamp,
      timestamp: span.timestamp,
      data: {},
    })),
  }
}
