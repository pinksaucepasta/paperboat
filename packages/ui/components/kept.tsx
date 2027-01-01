"use client"

import { Fragment, useEffect, useRef } from "react"
import { withCount } from "@/components/shell-scripts"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { useKeepCount, useLastCount, useLastCounts } from "@/lib/last-count"
import { useHydrated } from "@/lib/use-hydrated"
import { cn } from "@/lib/utils"

/* What a page can't know the size of before its data comes keeps the size it had there the last time, never what it said. */

/** A value that others stand beside; without `children` a placeholder as wide as it was, else as `className` says. */
export function KeptWidth({
  name,
  className,
  children,
}: {
  name: string
  className?: string
  children?: React.ReactNode
}) {
  const key = `{path}:width-${name}`
  const value = useRef<HTMLSpanElement>(null)
  const keepCount = useKeepCount()
  const last = useLastCount(key, undefined)
  useEffect(() => {
    const measure = () => value.current?.offsetWidth && keepCount(key, value.current.offsetWidth)
    measure()
    // The web font is wider than its stand-in.
    if (document.fonts.status === "loading") void document.fonts.ready.then(measure)
  })
  if (children === undefined) return <Skeleton className={className} style={last ? { width: last } : undefined} />
  return <span ref={value}>{children}</span>
}

/** The height an element (`ref`) had on this page the last time; it is kept while `drawn`. */
export function useKeptHeight<Element extends HTMLElement = HTMLDivElement>(name: string, drawn: boolean) {
  const key = `{path}:height-${name}`
  const ref = useRef<Element>(null)
  const keepCount = useKeepCount()
  const last = useLastCount(key, undefined)
  useEffect(() => {
    const el = ref.current
    if (!drawn || !el) return
    const size = new ResizeObserver(() => keepCount(key, el.offsetHeight))
    size.observe(el)
    return () => size.disconnect()
  }, [key, drawn, keepCount])
  return [ref, last] as const
}

/**
 * The height each row of a list (`ref`) had on this page the last time, for rows whose text may wrap; they are kept while
 * `drawn`, those of one server page (no list draws more placeholders).
 */
export function useKeptRows<Element extends HTMLElement = HTMLUListElement>(name: string, drawn: boolean) {
  const key = `{path}:heights-${name}`
  const ref = useRef<Element>(null)
  const keepCount = useKeepCount()
  const last = useLastCounts(key, undefined)
  useEffect(() => {
    const el = ref.current
    if (!drawn || !el) return
    const size = new ResizeObserver(() =>
      keepCount(
        key,
        [...el.children]
          .slice(0, 50)
          .map((row) => (row as HTMLElement).offsetHeight)
          .join("."),
      ),
    )
    size.observe(el)
    return () => size.disconnect()
  }, [key, drawn, keepCount])
  const heightOf = (row: number) => last?.[row] || undefined
  return [ref, heightOf] as const
}

/** A row's title (`text-sm`) and what is under it (`text-xs`), on as many lines as a row `height` px high (py-2, one border) has. */
export function RowTextSkeleton({ height = 0, detail = "w-72" }: { height?: number; detail?: string }) {
  return (
    <div className="min-w-0 flex-1">
      <TextSkeleton className="w-48" />
      {Array.from({ length: Math.max(1, Math.round((height - 39) / 18)) }, (_, line) => (
        <TextSkeleton key={line} line="text-xs" className={detail} />
      ))}
    </div>
  )
}

/** Text that may wrap (`text-sm`): without `children` as many lines as it took, each as `className` says. */
export function KeptLines({
  name,
  className = "w-64",
  children,
}: {
  name: string
  className?: string
  children?: React.ReactNode
}) {
  const [text, height = 22] = useKeptHeight(name, children !== undefined)
  return (
    <div ref={text}>
      {children ??
        Array.from({ length: Math.max(1, Math.round(height / 22)) }, (_, line) => (
          <TextSkeleton key={line} className={className} />
        ))}
    </div>
  )
}

/**
 * The sections of a record's page that only some records have (what waits for you, what can be done to it). Without
 * `children` a placeholder as high as they were (`first` before that), drawn as a section with its rows; nothing where
 * there were none.
 */
export function KeptPart({
  name,
  first = 0,
  className,
  children,
}: {
  name: string
  first?: number
  className?: string
  children?: React.ReactNode
}) {
  const loading = children === undefined
  const [part, last = first] = useKeptHeight(name, !loading)
  if (!loading)
    return (
      <div ref={part} className={cn("flex flex-col empty:hidden", className)}>
        {children}
      </div>
    )
  if (!last) return null
  return (
    <div className="shrink-0 overflow-hidden" style={{ height: last }} data-kept>
      <TextSkeleton line="min-h-8 mb-3" className="w-32" />
      {Array.from({ length: Math.ceil(last / 65) }, (_, row) => (
        <div key={row} className="flex h-16 items-center justify-between gap-6 border-t border-divider">
          <div>
            <TextSkeleton className="w-40" />
            <TextSkeleton className="w-64" />
          </div>
          <Skeleton className="h-8 w-16" />
        </div>
      ))}
    </div>
  )
}

/**
 * The placeholders of a list that is no table: as many `children` in a box (`className`) as it had the last time (`name`:
 * its useLastCount key), `first` before that, and `none` where it had none. HTML made on the server can't know that. React
 * goes on with that HTML, so nothing in it may come or go: it has twelve and `none`, and the script after them only hides.
 */
export function KeptPlaceholders({
  name,
  first,
  none,
  className,
  children,
}: {
  name: string
  first: number
  none: React.ReactNode
  className?: string
  children: React.ReactNode
}) {
  const count = useLastCount(name, undefined) ?? first
  if (useHydrated())
    return count === 0 ? (
      none
    ) : (
      <div className={className}>
        {Array.from({ length: Math.min(count, 50) }, (_, index) => (
          <Fragment key={index}>{children}</Fragment>
        ))}
      </div>
    )
  return (
    <>
      <div className="contents" hidden suppressHydrationWarning>
        {none}
      </div>
      <div className={className} suppressHydrationWarning>
        {Array.from({ length: 12 }, (_, index) => (
          <div key={index} className="contents" hidden={index >= first} suppressHydrationWarning>
            {children}
          </div>
        ))}
      </div>
      <script
        // A function's source differs between the server's build and the browser's.
        suppressHydrationWarning
        dangerouslySetInnerHTML={{
          __html: withCount(
            name,
            `if(n!==null){var b=s.previousElementSibling;b.hidden=!+n;b.previousElementSibling.hidden=+n>0;` +
              `[].forEach.call(b.children,function(e,i){e.hidden=i>=+n})}`,
          ),
        }}
      />
    </>
  )
}
