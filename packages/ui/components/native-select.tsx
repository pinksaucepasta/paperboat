import { CaretUpDownIcon } from "@phosphor-icons/react/dist/ssr"
import { cn } from "@/lib/utils"

/** The browser's own select (its picker suits phones and screen readers), drawn like the other fields. */
export function NativeSelect({ className, children, ...props }: React.ComponentProps<"select">) {
  return (
    <span className={cn("relative flex", className)}>
      <select
        className="h-7 w-full min-w-0 appearance-none truncate rounded-md border border-input bg-input/20 pr-7 pl-2 text-sm md:text-xs/relaxed outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30 disabled:opacity-50 dark:bg-input/30 [&>option]:bg-popover [&>option]:text-popover-foreground"
        {...props}
      >
        {children}
      </select>
      <CaretUpDownIcon
        aria-hidden
        className="pointer-events-none absolute top-1/2 right-2 size-3.5 -translate-y-1/2 text-muted-foreground"
      />
    </span>
  )
}
