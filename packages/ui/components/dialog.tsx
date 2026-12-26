"use client"

import { cn } from "cn"
import { XIcon } from "@phosphor-icons/react"

import { Button } from "@/components/button"
import { DialogClose, DialogContent as UiDialogContent, DialogTitle as UiDialogTitle } from "@/components/ui/dialog"
import { useReturnFocus } from "@/hooks/use-return-focus"
import { wholeText } from "@/lib/utils"

export * from "@/components/ui/dialog"

/** shadcn's dialog with its close button at the controls' height; it scrolls when it is higher than the window. */
export function DialogContent({
  className,
  children,
  showCloseButton = true,
  ...props
}: React.ComponentProps<typeof UiDialogContent>) {
  const { popup, mark } = useReturnFocus()
  return (
    <UiDialogContent
      showCloseButton={false}
      className={cn(
        "max-h-[calc(100dvh-2rem)] grid-cols-1 overflow-y-auto rounded-lg",
        className as string | undefined,
      )}
      {...popup}
      {...props}
    >
      {mark}
      {children}
      {showCloseButton && (
        <DialogClose render={<Button variant="ghost" size="icon-lg" className="absolute top-2 right-2" />}>
          <XIcon />
          <span className="sr-only">Close</span>
        </DialogClose>
      )}
    </UiDialogContent>
  )
}

/** A dialog's heading is one line: cut with an ellipsis before the close button, whole on hover. */
export function DialogTitle({ className, ...props }: React.ComponentProps<typeof UiDialogTitle>) {
  return (
    <UiDialogTitle
      className={cn("truncate pr-8", className as string | undefined)}
      title={wholeText(props.children as React.ReactNode)}
      {...props}
    />
  )
}
