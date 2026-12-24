import { cn } from "@/lib/utils"

const levels = { now: "bg-destructive", today: "bg-warning", later: "bg-muted-foreground/35", ok: "bg-success" }

/** How urgent a problem is. */
export const LevelDot = ({ tone }: { tone: keyof typeof levels }) => (
  <span className={cn("mt-1.5 size-2 shrink-0 self-start rounded-full", levels[tone])} aria-hidden />
)
