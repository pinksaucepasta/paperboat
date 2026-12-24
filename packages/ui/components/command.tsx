"use client"

import { cn } from "cn"

import { Command as UiCommand, CommandInput as UiCommandInput } from "@/components/ui/command"

export * from "@/components/ui/command"

/** shadcn's command list with its search field at the controls' height and text size. */
export function Command({ className, ...props }: React.ComponentProps<typeof UiCommand>) {
  return (
    <UiCommand
      className={cn("**:data-[slot=command-input-wrapper]:py-1", className as string | undefined)}
      {...props}
    />
  )
}

export function CommandInput({ className, ...props }: React.ComponentProps<typeof UiCommandInput>) {
  return (
    <UiCommandInput
      className={cn("h-8 text-xs/relaxed md:text-xs/relaxed", className as string | undefined)}
      {...props}
    />
  )
}
