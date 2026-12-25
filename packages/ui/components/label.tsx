"use client"

import { cn } from "cn"

import { Label as UiLabel } from "@/components/ui/label"

/** shadcn's label around a checkbox or beside a setting: in the text around it, not a field's small medium one. */
export function Label({ className, ...props }: React.ComponentProps<typeof UiLabel>) {
  return (
    <UiLabel className={cn("text-[length:inherit] leading-[inherit] font-normal select-auto", className)} {...props} />
  )
}
