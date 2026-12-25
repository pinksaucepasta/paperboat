"use client"

import { cn } from "cn"
import { XIcon } from "@phosphor-icons/react"

import { Button } from "@/components/button"
import { DialogClose, DialogContent as UiDialogContent } from "@/components/ui/dialog"
import { useReturnFocus } from "@/hooks/use-return-focus"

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
