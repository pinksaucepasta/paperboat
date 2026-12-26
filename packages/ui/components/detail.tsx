import { CopyRow } from "@/components/copy-button"
import { cn } from "@/lib/utils"

/** One fact of a record: its label and value, in a `<dl>` with the grid of the page. */
export function Detail({
  label,
  mono,
  copy,
  control,
  tip,
  children,
}: {
  label: string
  /** An ⓘ after the label. */
  tip?: React.ReactNode
  mono?: boolean
  copy?: string
  /** The value is its own full-width control (like the copy rows), so it is not clipped. */
  control?: boolean
  children: React.ReactNode
}) {
  const value = children || <span className="text-muted-foreground">—</span>
  // Never cut off, a time neither, which stays on one line elsewhere.
  const whole = "block whitespace-normal wrap-anywhere [&_time]:whitespace-normal"
  return (
    // A label is one line: its column holds the longest, and on a phone the value goes under it.
    <div className="flex min-h-11 min-w-0 items-center gap-4 border-b border-divider py-1 text-sm max-sm:flex-col max-sm:items-stretch max-sm:justify-center max-sm:gap-0.5 max-sm:py-2">
      <dt className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-muted-foreground sm:w-44">
        {label}
        {tip}
      </dt>
      <dd className={cn("min-w-0 flex-1 max-sm:flex-none", mono && "font-mono text-code")}>
        {copy ? (
          // What is copied needs no second line: it is whole on hover and in the clipboard.
          <CopyRow value={copy} title={copy} className="-ml-2.5">
            {value}
          </CopyRow>
        ) : control ? (
          value
        ) : (
          <div className={whole}>{value}</div>
        )}
      </dd>
    </div>
  )
}
