"use client"

import { cn } from "cn"

import { Switch as UiSwitch } from "@/components/ui/switch"

/** shadcn's switch; off, it can be seen on a dark panel. */
export function Switch({ className, ...props }: React.ComponentProps<typeof UiSwitch>) {
  return <UiSwitch className={cn("dark:data-unchecked:bg-white/20", className as string | undefined)} {...props} />
}
