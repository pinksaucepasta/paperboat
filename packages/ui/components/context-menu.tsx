"use client"

import { cn } from "cn"

import {
  ContextMenuContent as UiContextMenuContent,
  ContextMenuSubContent as UiContextMenuSubContent,
} from "@/components/ui/context-menu"

export * from "@/components/ui/context-menu"

const solid =
  "bg-popover before:hidden **:data-[variant=destructive]:**:text-destructive! **:data-[variant=destructive]:text-destructive!"

/** shadcn's context menu, solid: what is behind a menu does not show through it, and what destroys is red. */
export function ContextMenuContent({ className, ...props }: React.ComponentProps<typeof UiContextMenuContent>) {
  return <UiContextMenuContent className={cn(solid, className as string | undefined)} {...props} />
}

export function ContextMenuSubContent({ className, ...props }: React.ComponentProps<typeof UiContextMenuSubContent>) {
  return <UiContextMenuSubContent className={cn(solid, className as string | undefined)} {...props} />
}
