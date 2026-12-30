"use client"

import { useEffect, useRef } from "react"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { keepCount, useLastCount } from "@/lib/last-count"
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
  const last = useLastCount(key, undefined)
  useEffect(() => {
    if (value.current?.offsetWidth) keepCount(key, value.current.offsetWidth)
  })
  if (children === undefined) return <Skeleton className={className} style={last ? { width: last } : undefined} />
  return <span ref={value}>{children}</span>
}

/**
 * The sections of a record's page that only some records have (what waits for you, what can be done to it). Without
 * `children` a placeholder as high as they were, drawn as a section with its rows; nothing where there were none.
 */
export function KeptPart({
  name,
  className,
  children,
}: {
  name: string
  className?: string
  children?: React.ReactNode
}) {
  const key = `{path}:height-${name}`
  const part = useRef<HTMLDivElement>(null)
  const last = useLastCount(key, undefined)
  const loading = children === undefined
  useEffect(() => {
    const el = part.current
    if (loading || !el) return
    const size = new ResizeObserver(() => keepCount(key, el.offsetHeight))
    size.observe(el)
    return () => size.disconnect()
  }, [key, loading])
  if (!loading)
    return (
      <div ref={part} className={cn("flex flex-col empty:hidden", className)}>
        {children}
      </div>
    )
  if (!last) return null
  return (
    <div className="overflow-hidden" style={{ height: last }}>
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
