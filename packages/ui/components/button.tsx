"use client"

import { cn } from "cn"

import { Button as UiButton } from "@/components/ui/button"
import { useHydrated } from "@/lib/use-hydrated"

/** shadcn's button as the console and admin use it: 32 px unless a size is named, outlined with the fields' border. */
export function Button({
  variant = "default",
  size = "lg",
  className,
  disabled,
  ...props
}: React.ComponentProps<typeof UiButton>) {
  const hydrated = useHydrated()
  // The server's HTML shows the button before React attaches its handler, and a click then would be
  // lost without a trace, so it waits disabled until it works. A link (`render`) works from the start.
  const waiting = !hydrated && !props.render && props.nativeButton !== false
  return (
    <UiButton
      variant={variant}
      size={size}
      // bg-clip-border: a filled button is painted as high as an outlined one.
      className={cn("bg-clip-border", variant === "outline" && "border-input", className as string | undefined)}
      {...props}
      {...(waiting && { "aria-busy": true })}
      disabled={waiting || disabled}
    />
  )
}
