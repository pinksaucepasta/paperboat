import { cn } from "@/lib/utils"

/** What a dot sits beside: a name in lowercase (every machine's), a list with names of both kinds, or, left out, a capital. */
export type Letters = "small" | "mixed"

/** Green when online, red when `bad`, amber when `warn` (partly working), grey otherwise. */
export function StatusDot({
  online,
  warn,
  bad,
  letters,
  className,
}: {
  online: boolean
  warn?: boolean
  bad?: boolean
  letters?: Letters
  className?: string
}) {
  return (
    <span
      aria-hidden
      className={cn(
        "inline-block size-2 shrink-0 rounded-full",
        letters === "small" && "dot-small-letters",
        letters === "mixed" && "dot-mixed-letters",
        online ? "bg-success" : bad ? "bg-destructive" : warn ? "bg-warning" : "bg-muted-foreground/35",
        className,
      )}
    />
  )
}
