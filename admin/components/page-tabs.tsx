"use client"

import { cn } from "@/lib/utils"

/**
 * The one tab bar (console/components/page-tabs.tsx, console/DESIGN.md "Tabs and filters"): the first thing
 * in the content it switches, above the toolbar. Arrow keys, Home and End move the selection.
 */
export function PageTabs<Id extends string>({ label, tabs, value, onChange }: { label: string; tabs: readonly (readonly [Id, string])[]; value: Id; onChange: (id: Id) => void }) {
  const move = (key: string, index: number) => {
    const step = key === "ArrowLeft" ? index - 1 : key === "ArrowRight" ? index + 1 : key === "Home" ? 0 : key === "End" ? tabs.length - 1 : undefined
    if (step === undefined) return false
    const [id] = tabs[(step + tabs.length) % tabs.length]
    onChange(id)
    document.getElementById(`page-tab-${id}`)?.focus()
    return true
  }
  return (
    // The divider is on a wrapper and the row overlaps it by 1px: the underline sits on the line without the
    // sideways-scrolling row also scrolling vertically.
    <div className="border-b border-divider">
      <div role="tablist" aria-label={label} className="-mb-px no-scrollbar flex gap-1 overflow-x-auto overflow-y-hidden">
        {tabs.map(([id, title], index) => (
          <button
            key={id}
            id={`page-tab-${id}`}
            type="button"
            role="tab"
            aria-controls="page-panel"
            aria-selected={value === id}
            tabIndex={value === id ? 0 : -1}
            onClick={() => onChange(id)}
            onKeyDown={(event) => move(event.key, index) && event.preventDefault()}
            className={cn(
              "shrink-0 rounded-t-sm border-b-2 border-transparent px-2.5 pb-2.5 text-sm whitespace-nowrap text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset",
              value === id && "border-foreground text-foreground",
            )}
          >
            {title}
          </button>
        ))}
      </div>
    </div>
  )
}

/** A tab bar and what it switches. */
export function Tabbed<Id extends string>({ label, tabs, value, onChange, children }: React.ComponentProps<typeof PageTabs<Id>> & { children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-6">
      <PageTabs label={label} tabs={tabs} value={value} onChange={onChange} />
      <div id="page-panel" role="tabpanel" aria-labelledby={`page-tab-${value}`} className="flex min-w-0 flex-col gap-6">
        {children}
      </div>
    </div>
  )
}
