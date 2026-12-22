"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { Button } from "@/components/ui/button"
import { PopoverTrigger } from "@/components/ui/popover"

/**
 * The trigger every breadcrumb picker uses (workspace, machine): the crumb itself, which
 * brightens on hover and while open, with no box. Keeping one trigger keeps the pickers alike.
 */
export function CrumbPickerTrigger({ children }: { children: React.ReactNode }) {
  return (
    <PopoverTrigger className="flex h-7 max-w-full min-w-0 items-center gap-2 rounded-sm text-sm font-medium text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:text-foreground">
      {children}
      <CaretUpDownIcon className="size-3.5 shrink-0" />
    </PopoverTrigger>
  )
}

/** The same picker as a form's field: full width, bordered and as high as the inputs beside it. */
export function FieldPickerTrigger({ children }: { children: React.ReactNode }) {
  return (
    <PopoverTrigger
      render={
        <Button
          type="button"
          variant="outline"
          className="w-full min-w-0 justify-between border-input bg-input/20 font-normal dark:bg-input/30"
        />
      }
    >
      <span className="flex min-w-0 items-center gap-2">{children}</span>
      <CaretUpDownIcon className="text-muted-foreground" />
    </PopoverTrigger>
  )
}

/** Picker rows mark the current item by weight; cmdk's own check follows the highlight instead. */
export const pickerOption = "[&_[data-slot=command-check]]:hidden"
