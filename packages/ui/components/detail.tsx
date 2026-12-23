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
    <div className="flex min-h-11 min-w-0 items-center gap-4 border-b border-divider py-1 text-sm">
      <dt className="flex w-28 shrink-0 items-center gap-1.5 text-muted-foreground">
        {label}
        {tip}
      </dt>
      <dd className={cn("min-w-0 flex-1", mono && "font-mono text-code")}>
        {copy ? (
          <CopyRow value={copy} className="-ml-2.5">
            <span className={whole}>{value}</span>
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
