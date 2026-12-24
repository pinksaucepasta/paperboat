"use client"

import { XIcon } from "@phosphor-icons/react"

import { Button } from "@/components/button"
import { DialogClose, DialogContent as UiDialogContent } from "@/components/ui/dialog"

export * from "@/components/ui/dialog"

/** shadcn's dialog with its close button at the controls' height. */
export function DialogContent({
  children,
  showCloseButton = true,
  ...props
}: React.ComponentProps<typeof UiDialogContent>) {
  return (
    <UiDialogContent showCloseButton={false} {...props}>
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
