import { Section } from "@/components/section"
import { Empty, EmptyHeader, EmptyMedia } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

/* Loading states shaped like what they stand in for, so nothing moves when the data lands. */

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

/** A Section while its data loads: its title over `rows` label–value rows the size of `Row`. */
export function SectionSkeleton({ title, rows }: { title: string; rows: number }) {
  return (
    <Section title={title}>
      {Array.from({ length: rows }, (_, index) => (
        <div key={index} className="flex min-h-11 items-center justify-between gap-6 border-b border-divider py-1">
          <Skeleton className="h-4 w-28" />
          <Skeleton className="h-4 w-36" />
        </div>
      ))}
    </Section>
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
            <Skeleton className="my-0.5 h-4 w-40" />
            <Skeleton className={cn("my-0.5 h-4 max-w-full", detail)} />
          </div>
          {action && <Skeleton className="h-8 w-16 shrink-0" />}
        </div>
      ))}
    </div>
  )
}

/** A centered `Empty` (icon, title, line) while it is not yet known which one shows. */
export function EmptySkeleton() {
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <Skeleton className="size-full" />
        </EmptyMedia>
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-4 w-72 max-w-full" />
      </EmptyHeader>
    </Empty>
  )
}
