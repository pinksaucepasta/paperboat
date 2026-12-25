"use client"

import { XIcon } from "@phosphor-icons/react"

import { Button } from "@/components/button"
import { SheetClose, SheetContent as UiSheetContent } from "@/components/ui/sheet"
import { useReturnFocus } from "@/hooks/use-return-focus"

export * from "@/components/ui/sheet"

/** shadcn's sheet with its close button at the controls' height. */
export function SheetContent({
  children,
  showCloseButton = true,
  ...props
}: React.ComponentProps<typeof UiSheetContent>) {
  const { popup, mark } = useReturnFocus()
  return (
    <UiSheetContent showCloseButton={false} {...popup} {...props}>
      {mark}
      {children}
      {showCloseButton && (
        <SheetClose render={<Button variant="ghost" size="icon-lg" className="absolute top-4 right-4" />}>
          <XIcon />
          <span className="sr-only">Close</span>
        </SheetClose>
      )}
    </UiSheetContent>
  )
}
