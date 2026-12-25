"use client"

import { cn } from "cn"

import { ContextMenuContent as UiContextMenuContent } from "@/components/ui/context-menu"

export * from "@/components/ui/context-menu"

/** shadcn's context menu, solid: what is behind a menu does not show through it, and what destroys is red. */
export function ContextMenuContent({ className, ...props }: React.ComponentProps<typeof UiContextMenuContent>) {
  return (
    <UiContextMenuContent
      className={cn(
        "bg-popover before:hidden **:data-[variant=destructive]:**:text-destructive! **:data-[variant=destructive]:text-destructive!",
        className as string | undefined,
      )}
      {...props}
    />
  )
}
