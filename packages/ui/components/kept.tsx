"use client"

import { useEffect, useRef } from "react"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { useKeepCount, useLastCount } from "@/lib/last-count"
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
 * `drawn`. shortcut: only the first six rows, up to 255 px each: as many as one count holds.
 */
export function useKeptRows<Element extends HTMLElement = HTMLUListElement>(name: string, drawn: boolean) {
  const key = `{path}:rows-${name}`
  const ref = useRef<Element>(null)
  const keepCount = useKeepCount()
  const last = useLastCount(key, undefined) ?? 0
  useEffect(() => {
    const el = ref.current
    if (!drawn || !el) return
    const size = new ResizeObserver(() =>
      keepCount(
        key,
        [...el.children]
          .slice(0, 6)
          .reduce((sum, row, n) => sum + Math.min(255, (row as HTMLElement).offsetHeight) * 256 ** n, 0),
      ),
    )
    size.observe(el)
    return () => size.disconnect()
  }, [key, drawn, keepCount])
  const heightOf = (row: number) => (row < 6 && Math.floor(last / 256 ** row) % 256) || undefined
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
