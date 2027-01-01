"use client"

import { Button } from "@/components/button"
import { Time } from "@/components/time"
import { cn } from "@/lib/utils"

export const bellRowClass = "flex flex-col gap-2 border-b border-divider py-3 last:border-b-0"

/** One entry of a header bell that can be read: a dot while unread, and "Mark as read". */
export function BellRow({
  read,
  title,
  body,
  at,
  link,
  dot = "bg-primary",
  onRead,
  pending,
}: {
  read: boolean
  title: React.ReactNode
  body?: string
  at: string
  link?: React.ReactNode
  /** The colour of the unread dot. */
  dot?: string
  onRead?: () => void
  pending?: boolean
}) {
  return (
    <div className={bellRowClass} data-notice-read={read}>
      <div className="flex min-w-0 items-baseline gap-2">
        {!read && (
          <span className={cn("size-2 shrink-0 self-center rounded-full", dot)}>
            <span className="sr-only">Unread</span>
          </span>
        )}
        <span className={cn("min-w-0 break-words", !read && "font-medium")} data-sentence>
          {title}
        </span>
      </div>
      {body && (
        <p className="break-words text-muted-foreground" data-sentence>
          {body}
        </p>
      )}
      <div className="flex items-center gap-3 text-xs text-muted-foreground">
        <Time iso={at} relative />
        {link}
        {!read && onRead && (
          <Button variant="secondary" className="ml-auto" disabled={pending} onClick={onRead}>
            Mark as read
          </Button>
        )}
      </div>
    </div>
  )
}
