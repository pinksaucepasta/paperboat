"use client"

import { InfoIcon } from "@phosphor-icons/react"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

/**
 * The ⓘ beside a title or column header, for an explanation the page can do without. A popover rather than a
 * tooltip: it opens on hover, on a tap and from the keyboard.
 */
export function InfoTip({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger
        openOnHover
        delay={100}
        aria-label={label}
        // The padding widens the target without moving the text around it.
        className="relative z-10 -m-1.5 inline-flex rounded-sm p-1.5 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
      >
        <InfoIcon className="size-3.5" />
      </PopoverTrigger>
      <PopoverContent aria-label={label} side="top" className="w-max max-w-72 gap-1 px-3 py-2 font-normal">
        {children}
      </PopoverContent>
    </Popover>
  )
}
