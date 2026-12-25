"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { cn } from "cn"

import { NativeSelect as UiNativeSelect } from "@/components/ui/native-select"

/** shadcn's native select (its picker suits phones and screen readers) at the controls' height, with our fields' caret. */
export function NativeSelect({ className, ...props }: React.ComponentProps<typeof UiNativeSelect>) {
  return (
    <div className={cn("relative flex", className)}>
      <UiNativeSelect
        className="w-full [&_option]:bg-popover [&_option]:text-popover-foreground [&>select]:h-8 [&>select]:truncate [&>select]:pr-7 [&>select]:pl-2.5 [&>select]:transition-none dark:[&>select]:hover:bg-input/30 [&>svg]:hidden"
        {...props}
      />
      <CaretUpDownIcon
        aria-hidden
        className="pointer-events-none absolute top-1/2 right-2 size-3.5 -translate-y-1/2 text-muted-foreground"
      />
    </div>
  )
}
