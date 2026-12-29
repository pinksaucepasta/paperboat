import { cn } from "@/lib/utils"

/** Green when online, red when `bad`, amber when `warn` (partly working), grey otherwise. Beside words: `WithDot`. */
export function StatusDot({
  online,
  warn,
  bad,
  className,
}: {
  online: boolean
  warn?: boolean
  bad?: boolean
  className?: string
}) {
  return (
    <span
      aria-hidden
      className={cn(
        "inline-block size-2 shrink-0 rounded-full",
        online ? "bg-success" : bad ? "bg-destructive" : warn ? "bg-warning" : "bg-muted-foreground/35",
        className,
      )}
    />
  )
}

/** A name, or a line of words, with its state's dot: one distance everywhere. The dot stands on the words' baseline and
    goes up to the middle of the letters, so no row or line height moves it. Which letters is set by the kind of name,
    not by the name at hand, so a list's dots stay in line: the small ones for names that are only ever lowercase (a
    machine, a service, an address, a domain), `capitals` for those written freely (a region, a node, a phone, a team,
    a tunnel). `className` is the words' font, which places the dot. */
export function WithDot({
  dot,
  capitals,
  before,
  className,
  children,
}: {
  dot: React.ReactNode
  capitals?: boolean
  before?: boolean
  className?: string
  /** What writes the name. */
  children: React.ReactNode
}) {
  const mark = dot && (
    <span className={cn("flex shrink-0", capitals ? "dot-capital-letters" : "dot-small-letters")}>{dot}</span>
  )
  return (
    <span className={cn("flex min-w-0 items-baseline gap-2", className)}>
      {before && mark}
      {children}
      {!before && mark}
    </span>
  )
}
