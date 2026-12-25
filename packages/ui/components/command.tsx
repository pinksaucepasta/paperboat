"use client"

import { cn } from "cn"

import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/dialog"
import {
  Command as UiCommand,
  type CommandDialog as UiCommandDialog,
  CommandEmpty as UiCommandEmpty,
  CommandInput as UiCommandInput,
  CommandItem as UiCommandItem,
} from "@/components/ui/command"

export * from "@/components/ui/command"

/** shadcn's command list; its search field is the list's first line, at the controls' height, instead of a box in it. */
export function Command({ className, ...props }: React.ComponentProps<typeof UiCommand>) {
  return (
    <UiCommand
      className={cn(
        "rounded-lg",
        "[&_[data-slot=command-input-wrapper]]:border-b [&_[data-slot=command-input-wrapper]]:border-divider [&_[data-slot=command-input-wrapper]]:px-3 [&_[data-slot=command-input-wrapper]]:py-1",
        "[&_[data-slot=input-group]]:gap-2 [&_[data-slot=input-group]]:border-0 [&_[data-slot=input-group]]:bg-transparent!",
        "[&_[data-slot=input-group-addon]]:p-0 [&_[data-slot=input-group-addon]>svg]:size-4 [&_[data-slot=input-group-addon]>svg]:opacity-100",
        className as string | undefined,
      )}
      {...props}
    />
  )
}

/** shadcn's command dialog, in our dialog. */
export function CommandDialog({
  title,
  description,
  children,
  className,
  showCloseButton = false,
  ...props
}: React.ComponentProps<typeof UiCommandDialog>) {
  return (
    <Dialog {...props}>
      <DialogHeader className="sr-only">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{description}</DialogDescription>
      </DialogHeader>
      <DialogContent
        className={cn("top-1/3 translate-y-0 overflow-hidden p-0", className)}
        showCloseButton={showCloseButton}
      >
        {children}
      </DialogContent>
    </Dialog>
  )
}

export function CommandInput({ className, ...props }: React.ComponentProps<typeof UiCommandInput>) {
  return (
    <UiCommandInput
      className={cn("h-8 pl-0! placeholder:text-muted-foreground", className as string | undefined)}
      {...props}
    />
  )
}

export function CommandEmpty({ className, ...props }: React.ComponentProps<typeof UiCommandEmpty>) {
  return <UiCommandEmpty className={cn("text-sm text-muted-foreground", className as string | undefined)} {...props} />
}

export function CommandItem({ className, ...props }: React.ComponentProps<typeof UiCommandItem>) {
  return <UiCommandItem className={cn("min-h-8 text-sm", className as string | undefined)} {...props} />
}
