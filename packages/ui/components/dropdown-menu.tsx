"use client"

import { cn } from "cn"

import {
  DropdownMenuContent as UiDropdownMenuContent,
  DropdownMenuSubContent as UiDropdownMenuSubContent,
} from "@/components/ui/dropdown-menu"

export * from "@/components/ui/dropdown-menu"

const solid =
  "bg-popover before:hidden **:data-[variant=destructive]:text-destructive! **:data-[variant=destructive]:**:text-destructive!"

/** shadcn's dropdown menu, solid: what is behind a menu does not show through it, and what destroys is red. */
export function DropdownMenuContent({ className, ...props }: React.ComponentProps<typeof UiDropdownMenuContent>) {
  return <UiDropdownMenuContent className={cn(solid, className as string | undefined)} {...props} />
}

export function DropdownMenuSubContent({ className, ...props }: React.ComponentProps<typeof UiDropdownMenuSubContent>) {
  return <UiDropdownMenuSubContent className={cn(solid, className as string | undefined)} {...props} />
}
