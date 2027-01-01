"use client"

import { BellIcon } from "@phosphor-icons/react"
import { Button } from "@/components/button"
import { headerPanel } from "@/components/crumb-picker"
import { Empty, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

/** The header's bell, always there like any inbox: the badge shows only while something waits. */
export function BellMenu({
  label,
  total,
  waiting,
  children,
}: {
  label: string
  total: number
  /** What the number counts, such as "waiting", for a screen reader. */
  waiting: string
  children: React.ReactNode
}) {
  return (
    <Popover>
      <PopoverTrigger
        render={
          <Button
            variant="ghost"
            size="icon-lg"
            className="relative"
            aria-label={total ? `${label}, ${total} ${waiting}` : label}
          />
        }
      >
        <BellIcon />
        {total > 0 && (
          <span className="absolute -top-0.5 -right-0.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-primary px-1 text-[0.625rem] leading-none font-medium text-primary-foreground tabular-nums">
            {total > 99 ? "99+" : total}
          </span>
        )}
      </PopoverTrigger>
      <PopoverContent
        aria-label={label}
        align="end"
        className={cn("max-h-[min(36rem,calc(100dvh-5rem))] w-104 gap-2 overflow-y-auto p-3 text-sm", headerPanel)}
      >
        {children}
      </PopoverContent>
    </Popover>
  )
}

/** What the bell opens when there is nothing. */
export const BellEmpty = ({ children }: { children: React.ReactNode }) => (
  <Empty className="py-16">
    <EmptyHeader>
      <EmptyMedia variant="icon">
        <BellIcon />
      </EmptyMedia>
      <EmptyTitle>{children}</EmptyTitle>
    </EmptyHeader>
  </Empty>
)
