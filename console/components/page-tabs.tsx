"use client"

import Link from "next/link"
import { useEffect, useRef } from "react"
import { formatCount } from "@/lib/billing"
import { cn } from "@/lib/utils"
import { Skeleton } from "@/components/ui/skeleton"

export type PageTab<Id extends string = string> = {
  id: Id
  title: string
  /** Rows behind the tab. A key that is present but undefined is still loading, and holds its place; null
   *  failed to load: it shows nothing, and keeps that place. */
  count?: number | null
  /** A tab that is a route of its own; without it the tab calls `onChange`. */
  href?: string
  /** An extra after the title, like the dot for unsaved changes. */
  mark?: React.ReactNode
}

/**
 * The one tab bar of the console (DESIGN.md, Tabs and filters): the first thing in the content it switches,
 * above the toolbar with search and filters. With `href`s it is navigation between routes; with `onChange` it is
 * a tab list (arrow keys, Home and End move the selection) whose panel takes `tabPanelProps`; with neither (the
 * static shell) its tabs are plain labels.
 */
export function PageTabs<Id extends string>({
  id: group = "page",
  label,
  tabs,
  value,
  onChange,
}: {
  /** Prefix of the tabs' and panels' element ids, when a page can show more than one tab bar. */
  id?: string
  /** What the tabs switch, for a screen reader ("Logs"). */
  label: string
  tabs: readonly PageTab<Id>[]
  value: Id | undefined
  onChange?: (id: Id) => void
}) {
  // On a phone the open tab can start outside the sideways-scrolling row: bring it into view.
  const bar = useRef<HTMLElement>(null)
  useEffect(() => {
    const show = () => {
      const open = bar.current?.querySelector("[aria-selected=true], [aria-current=page]")?.getBoundingClientRect()
      if (!bar.current || !open) return
      const row = bar.current.getBoundingClientRect()
      if (open.left < row.left || open.right > row.right)
        bar.current.scrollLeft += open.right - row.right + row.width / 4
    }
    show()
    // The web font is wider than its stand-in: a tab that fitted can end up cut.
    void document.fonts.ready.then(show)
  }, [value])
  const className = (id: Id) =>
    cn(
      "flex shrink-0 items-center gap-1.5 rounded-t-sm border-b-2 border-transparent px-2.5 pb-2.5 text-sm whitespace-nowrap text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset",
      value === id && "border-foreground text-foreground",
    )
  const content = (tab: PageTab<Id>) => (
    <>
      {tab.title}
      {tab.mark}
      {"count" in tab &&
        (tab.count === undefined ? (
          <Skeleton className="h-2.5 w-[1ch]" />
        ) : tab.count === null ? (
          <span aria-hidden className="w-[1ch]" />
        ) : (
          <span className="text-muted-foreground tabular-nums">{formatCount(tab.count)}</span>
        ))}
    </>
  )
  // The divider is on a wrapper and the row overlaps it by 1px: the active underline sits on the line without the
  // tabs overflowing, which would make the sideways-scrolling row scroll vertically too.
  const row = "-mb-px no-scrollbar flex gap-1 overflow-x-auto overflow-y-hidden"
  return (
    <div className="border-b border-divider">
      {onChange ? (
        <div ref={bar as React.RefObject<HTMLDivElement | null>} role="tablist" aria-label={label} className={row}>
          {tabs.map((tab, index) => (
            <button
              key={tab.id}
              id={`${group}-tab-${tab.id}`}
              type="button"
              role="tab"
              aria-controls={`${group}-panel-${tab.id}`}
              aria-selected={value === tab.id}
              tabIndex={value === tab.id ? 0 : -1}
              data-tab={tab.id}
              data-count={tab.count ?? undefined}
              onClick={() => onChange(tab.id)}
              onKeyDown={(event) => {
                const step = tabStep(event.key, index, tabs.length)
                if (step === undefined) return
                event.preventDefault()
                onChange(tabs[step].id)
                document.getElementById(`${group}-tab-${tabs[step].id}`)?.focus()
              }}
              className={className(tab.id)}
            >
              {content(tab)}
            </button>
          ))}
        </div>
      ) : (
        <nav ref={bar} aria-label={label} className={row}>
          {tabs.map((tab) =>
            tab.href === undefined ? (
              <span key={tab.id} aria-current={value === tab.id ? "page" : undefined} className={className(tab.id)}>
                {content(tab)}
              </span>
            ) : (
              <Link
                key={tab.id}
                href={tab.href}
                scroll={false}
                aria-current={value === tab.id ? "page" : undefined}
                className={className(tab.id)}
              >
                {content(tab)}
              </Link>
            ),
          )}
        </nav>
      )}
    </div>
  )
}

/** The element a tab shows, named by its tab. */
export const tabPanelProps = (id: string, group = "page") => ({
  id: `${group}-panel-${id}`,
  role: "tabpanel",
  "aria-labelledby": `${group}-tab-${id}`,
})

/** The tab an arrow, Home or End key moves to (wrapping at the ends), or undefined for other keys. */
function tabStep(key: string, index: number, count: number): number | undefined {
  if (key === "ArrowLeft") return (index + count - 1) % count
  if (key === "ArrowRight") return (index + 1) % count
  if (key === "Home") return 0
  if (key === "End") return count - 1
  return undefined
}
