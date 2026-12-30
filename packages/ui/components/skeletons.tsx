import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

/* Loading states shaped like what they stand in for, so nothing moves when the data lands. */

/** The place of one line of text: as high as that line, whatever its font (`line`), with a bar as high as its letters. */
export function TextSkeleton({ line = "text-sm", className }: { line?: string; className?: string }) {
  return (
    <span className={cn("flex h-[1lh] items-center", line)}>
      <Skeleton className={cn("h-[0.8em] max-w-full", className)} />
    </span>
  )
}

/** The place of a sentence that wraps: `children`, one about as long, as bars on every line it takes. */
export function SentenceSkeleton({ children }: { children: React.ReactNode }) {
  return (
    <span
      data-slot="skeleton"
      aria-hidden
      className="animate-pulse rounded-sm bg-muted box-decoration-clone text-transparent select-none **:text-transparent"
    >
      {children}
    </span>
  )
}

/** What is said instead of a list or card, as high as its placeholders were: the page does not move when they go. */
export function InPlaceOf({ placeholder, children }: { placeholder: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="grid flex-1 *:col-start-1 *:row-start-1 *:min-w-0">
      <div aria-hidden inert className="invisible flex flex-col">
        {placeholder}
      </div>
      {children}
    </div>
  )
}

/**
 * Two-line list rows (a name over a detail line, `min-h-14` like the lists) while they load;
 * `detail` is the detail line's width, `action` adds a button-sized placeholder on the right.
 */
export function ListSkeleton({
  rows,
  rowClassName = "min-h-14",
  detail = "w-80",
  action,
}: {
  rows: number
  rowClassName?: string
  detail?: string
  action?: boolean
}) {
  return (
    <div className="flex flex-col border-t border-divider">
      {Array.from({ length: rows }, (_, index) => (
        <div key={index} className={cn("flex items-center gap-3 border-b border-divider py-2", rowClassName)}>
          <div className="flex min-w-0 flex-1 flex-col justify-center">
            <TextSkeleton className="w-40" />
            <TextSkeleton className={detail} />
          </div>
          {action && <Skeleton className="h-8 w-16 shrink-0" />}
        </div>
      ))}
    </div>
  )
}
