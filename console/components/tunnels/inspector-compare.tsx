"use client"

import type { FileDiffMetadata } from "@pierre/diffs"
import { useEffect, useMemo, useState } from "react"
import { compareBodies, compareHeaders, type Part } from "@/lib/inspector/compare"
import type { Capture } from "@/lib/inspector/feed"
import type { CodeLang } from "@/components/code-view"
import { ErrorMessage } from "@/components/error-reference"
import { Fold } from "@/components/tunnels/inspector-body"
import { resultOf, span } from "@/components/tunnels/inspector-result"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { Skeleton } from "@/components/ui/skeleton"
import { useIsMobile } from "@/hooks/use-mobile"

type Shown = {
  before: string
  after: string
  error?: unknown
  diff?: FileDiffMetadata
  view?: typeof import("@/components/code-view").CodeDiff
}

/** Two texts, what changed marked; worked out off the page's thread. */
function TextDiff({ before, after, lang }: { before: string; after: string; lang: CodeLang }) {
  const phone = useIsMobile()
  const [shown, setShown] = useState<Shown>()
  useEffect(() => {
    const stop = new AbortController()
    import("@/components/code-view")
      .then(async (code) => {
        if (stop.signal.aborted) return
        // Two texts without a last newline differ in nothing there: no line says so.
        const end = before.endsWith("\n") || after.endsWith("\n") ? "" : "\n"
        const diff = await code.loadDiff(before && before + end, after && after + end, lang, stop.signal)
        if (!stop.signal.aborted) setShown({ before, after, diff, view: code.CodeDiff })
      })
      .catch((error: unknown) => {
        if (!stop.signal.aborted) setShown({ before, after, error })
      })
    return () => stop.abort()
  }, [before, after, lang])
  // The one worked out before stays away: it is of another request.
  const now = shown?.before === before && shown.after === after ? shown : undefined
  if (now?.error)
    return (
      <p className="text-sm text-destructive" role="alert">
        Couldn’t compare. <ErrorMessage error={now.error} />
      </p>
    )
  if (!now?.view || !now.diff) return <Skeleton className="h-24 w-full" />
  return (
    <div className="overflow-hidden rounded-md bg-surface" data-inspector-diff>
      <now.view diff={now.diff} split={!phone} />
    </div>
  )
}

/** A replay against the request it repeats: answer or request, body first. */
export function Compare({ original, replay }: { original: Capture; replay: Capture }) {
  const [part, setPart] = useState<Part>("response")
  const body = useMemo(() => compareBodies(original, replay, part), [original, replay, part])
  const headers = useMemo(() => compareHeaders(original, replay, part), [original, replay, part])
  const line = (name: string, record: Capture) => (
    <span className="min-w-0 truncate">
      {name}, <span className={resultOf(record).tone}>{resultOf(record).label}</span> in{" "}
      {span(record.started_at, record.finished_at)}
    </span>
  )
  return (
    <div className="flex flex-col gap-2">
      <ToggleGroup
        value={[part]}
        onValueChange={(next) => next[0] && setPart(next[0] as Part)}
        variant="outline"
        spacing={0}
        aria-label="What to compare"
      >
        <ToggleGroupItem value="response">Response</ToggleGroupItem>
        <ToggleGroupItem value="request">Request</ToggleGroupItem>
      </ToggleGroup>
      <div className="grid grid-cols-2 gap-3 text-sm text-muted-foreground tabular-nums">
        {line("First", original)}
        {line("Replay", replay)}
      </div>
      {"said" in body ? (
        <p className="py-2 text-sm">{body.said}</p>
      ) : (
        <>
          <TextDiff before={body.before} after={body.after} lang={body.json ? "jsonc" : "text"} />
          {body.note && <p className="text-xs text-muted-foreground">{body.note}</p>}
        </>
      )}
      <Fold title="Headers" detail={`${headers.changed || "none"} changed${headers.cut ? ", some weren’t kept" : ""}`}>
        {headers.changed > 0 ? (
          <TextDiff before={headers.before} after={headers.after} lang="text" />
        ) : (
          <p className="text-sm text-muted-foreground">
            {headers.cut
              ? "The headers that were kept are the same."
              : headers.before
                ? "The same headers."
                : "Neither has headers."}
          </p>
        )}
        {headers.cut && (
          <p className="pt-1.5 text-xs text-muted-foreground">
            Some headers weren’t kept, so changes in them don’t show.
          </p>
        )}
      </Fold>
    </div>
  )
}
