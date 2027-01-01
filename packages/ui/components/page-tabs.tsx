"use client"

import { fillKey, useLastCount } from "@/lib/last-count"
import Link from "next/link"
import { useLayoutEffect, useRef } from "react"
import { formatCount } from "@/lib/format"
import { useHydrated } from "@/lib/use-hydrated"
import { cn } from "@/lib/utils"
import { Skeleton } from "@/components/ui/skeleton"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"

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

const tabClass =
  "flex shrink-0 items-center gap-1.5 rounded-none rounded-t-sm border-0 border-b-2 border-transparent px-2.5 pt-0 pb-2.5 text-sm font-normal whitespace-nowrap text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset"
const openTab = "border-foreground text-foreground"
/** The same on shadcn's trigger, whose own classes say what an open tab's border is, by theme and by focus. */
const openTrigger =
  "focus-visible:border-transparent focus-visible:outline-none data-active:border-foreground data-active:focus-visible:border-foreground dark:group-data-[variant=line]/tabs-list:data-active:border-foreground"

/**
 * Scrolls a tab bar whose open tab is cut until that is in the middle, or as near as the bar goes. Its source is also an
 * inline script, so it uses nothing from outside itself.
 */
function showOpen(bar: Element) {
  const open = bar.querySelector("[aria-selected=true], [aria-current=page]")?.getBoundingClientRect()
  const row = bar.getBoundingClientRect()
  if (open && (open.left < row.left || open.right > row.right))
    bar.scrollLeft += (open.left + open.right - row.left - row.right) / 2
}

/**
 * Gives the counts still loading the width of the last time, which only the browser knows (`useLastCount`). Inline too.
 * What the admin panel keeps is in its HTML already.
 */
function fitCounts(bar: Element, fill: typeof fillKey, format: typeof formatCount) {
  bar.querySelectorAll<HTMLElement>("[data-last-count]").forEach((place) => {
    const last = localStorage.getItem("pb-rows:" + fill(place.dataset.lastCount!))
    if (last !== null) place.textContent = format(Number(last))
  })
}

/**
 * The one tab bar of the console (DESIGN.md, Tabs and filters): the first thing in the content it switches,
 * above the toolbar with search and filters. With `href`s it is navigation between routes; with `onChange` it is
 * shadcn's tab list (arrow keys, Home and End move the selection) whose panel takes `tabPanelProps`; with neither (the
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
  useLayoutEffect(() => {
    const show = () => bar.current && showOpen(bar.current)
    show()
    // The web font is wider than its stand-in: a tab that fitted can end up cut.
    void document.fonts.ready.then(show)
  }, [value])
  const content = (tab: PageTab<Id>) => (
    <>
      {tab.title}
      {tab.mark}
      {"count" in tab && <TabCount name={`${group}-${tab.id}`} count={tab.count} />}
    </>
  )
  // The divider is on a wrapper and the row overlaps it by 1px: the active underline sits on the line without the
  // tabs overflowing, which would make the sideways-scrolling row scroll vertically too.
  const row = "-mb-px no-scrollbar flex gap-1 overflow-x-auto overflow-y-hidden"
  return (
    <div className="border-b border-divider">
      {onChange ? (
        // `null`, not undefined: which tab is open is the page's to say, also while it does not know.
        <Tabs value={value ?? null} onValueChange={onChange} className="block">
          <TabsList
            ref={bar as React.RefObject<HTMLDivElement | null>}
            variant="line"
            activateOnFocus
            aria-label={label}
            className={cn(row, "w-full items-stretch justify-start p-0 group-data-horizontal/tabs:h-auto")}
          >
            {tabs.map((tab) => (
              <TabsTrigger
                key={tab.id}
                value={tab.id}
                id={`${group}-tab-${tab.id}`}
                // Named here: Base UI knows a panel only by an id it made itself.
                aria-controls={`${group}-panel-${tab.id}`}
                data-tab={tab.id}
                data-count={tab.count ?? undefined}
                className={cn(tabClass, "h-auto flex-none after:hidden", openTrigger)}
              >
                {content(tab)}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>
      ) : (
        <nav ref={bar} aria-label={label} className={row}>
          {tabs.map((tab) =>
            tab.href === undefined ? (
              <span
                key={tab.id}
                aria-current={value === tab.id ? "page" : undefined}
                className={cn(tabClass, value === tab.id && openTab)}
              >
                {content(tab)}
              </span>
            ) : (
              <Link
                key={tab.id}
                href={tab.href}
                scroll={false}
                aria-current={value === tab.id ? "page" : undefined}
                className={cn(tabClass, value === tab.id && openTab)}
              >
                {content(tab)}
              </Link>
            ),
          )}
        </nav>
      )}
      {/* The same in the first HTML, before anything is painted, and again with the web font, which can come before React. */}
      {!useHydrated() && (
        <script
          // A function's source differs between the server's build and the browser's.
          suppressHydrationWarning
          dangerouslySetInnerHTML={{
            __html:
              `try{(${fitCounts})(document.currentScript.parentNode,${fillKey},${formatCount})}catch(e){}` +
              `try{(function(show,bar){show(bar);document.fonts.ready.then(function(){show(bar)})})` +
              `(${showOpen},document.currentScript.parentNode.querySelector("nav,[role=tablist]"))}catch(e){}`,
          }}
        />
      )}
    </div>
  )
}

/** How much is behind a tab; while that loads, a place as wide as the number was the last time. */
function TabCount({ name, count }: { name: string; count: number | null | undefined }) {
  const key = `{path}:tab-${name}`
  const last = useLastCount(key, count ?? undefined)
  if (typeof count === "number") return <span className="text-muted-foreground tabular-nums">{formatCount(count)}</span>
  return (
    <span aria-hidden className="relative tabular-nums">
      <span className="invisible" data-last-count={key} suppressHydrationWarning>
        {formatCount(last ?? 0)}
      </span>
      {count === undefined && <Skeleton className="absolute inset-x-0 inset-y-[0.3em]" />}
    </span>
  )
}

/** The element a tab shows, named by its tab. */
export const tabPanelProps = (id: string, group = "page") => ({
  id: `${group}-panel-${id}`,
  role: "tabpanel",
  "aria-labelledby": `${group}-tab-${id}`,
})
