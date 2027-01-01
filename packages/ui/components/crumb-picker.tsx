"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { useEffect, useRef } from "react"
import { Button } from "@/components/button"
import { withCount } from "@/components/shell-scripts"
import { Skeleton } from "@/components/ui/skeleton"
import { useKeepCount, useLastCount } from "@/lib/last-count"
import { useShellHtml } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"
import { PopoverTrigger } from "@/components/ui/popover"

const crumb = "flex h-7 max-w-full min-w-0 items-center gap-2 text-sm"

/**
 * The trigger every breadcrumb picker uses (workspace, machine): the crumb itself, which
 * brightens on hover and while open, with no box. Keeping one trigger keeps the pickers alike.
 * Its width (not its name) is kept under `name` for CrumbSkeleton.
 */
export function CrumbPickerTrigger({ name, children }: { name: string; children: React.ReactNode }) {
  const trigger = useRef<HTMLButtonElement>(null)
  const keepCount = useKeepCount()
  useEffect(() => {
    const width = trigger.current?.offsetWidth
    if (width) keepCount(`crumb-${name}`, width)
  })
  return (
    <PopoverTrigger
      ref={trigger}
      className={cn(
        crumb,
        "rounded-sm font-medium text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:text-foreground",
      )}
    >
      {children}
      <CaretUpDownIcon className="size-3.5 shrink-0" />
    </PopoverTrigger>
  )
}

/** That trigger while its name is not known: as wide as it was last time, else as `className` says. */
export function CrumbSkeleton({ name, className }: { name: string; className: string }) {
  const key = `crumb-${name}`
  const width = useLastCount(key, undefined)
  const shell = useShellHtml()
  return (
    <>
      <span suppressHydrationWarning className={cn(crumb, className)} style={width ? { width } : undefined}>
        <Skeleton className="h-4 min-w-0 flex-1" />
        <CaretUpDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
      </span>
      {shell && (
        <script
          // A function's source differs between the server's build and the browser's.
          suppressHydrationWarning
          dangerouslySetInnerHTML={{ __html: withCount(key, `if(n)s.previousElementSibling.style.width=n+"px"`) }}
        />
      )}
    </>
  )
}

/**
 * A panel that opens from the header fills a phone's width, 8 px from both edges. The popover stops 5 px from an edge by
 * itself; the margins are the other 3.
 */
export const headerPanel = "max-sm:mx-[3px] max-sm:w-[calc(100vw-1rem)] max-sm:max-w-none"

/** The box of a picker that is a form's field: as high, as wide and as large in type as the inputs beside it. */
export const fieldBox = (
  <Button
    type="button"
    variant="outline"
    className="w-full min-w-0 justify-between border-input bg-input/20 px-2.5 font-normal dark:bg-input/30"
  />
)

/** What stands in that box: the value, and the one caret every such field has. */
export function FieldValue({ children }: { children: React.ReactNode }) {
  return (
    <>
      <span className="flex min-w-0 items-center gap-2">{children}</span>
      <CaretUpDownIcon className="size-3.5 text-muted-foreground" />
    </>
  )
}

/** The same box for a field that has only one answer: nothing to open, so muted and without a caret. */
export function FixedField({ children }: { children: React.ReactNode }) {
  return (
    <p className="flex h-8 items-center truncate rounded-md border border-input bg-input/20 px-2.5 text-xs/relaxed text-muted-foreground dark:bg-input/30">
      {children}
    </p>
  )
}

/** The same picker as a form's field. */
export function FieldPickerTrigger({ children }: { children: React.ReactNode }) {
  return (
    <PopoverTrigger render={fieldBox}>
      <FieldValue>{children}</FieldValue>
    </PopoverTrigger>
  )
}

/** Picker rows mark the current item by weight; cmdk's own check follows the highlight instead. */
export const pickerOption = "[&>svg:last-child]:hidden"
