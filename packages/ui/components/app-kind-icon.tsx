import { DotsNineIcon } from "@phosphor-icons/react"
import type { ComponentProps } from "react"
import { cn } from "cn"

/** The shared icon for a machine running the Paperboat app. */
export function AppKindIcon({ className, ...props }: ComponentProps<typeof DotsNineIcon>) {
  return <DotsNineIcon {...props} aria-hidden weight="bold" className={cn("size-4 shrink-0", className)} />
}
