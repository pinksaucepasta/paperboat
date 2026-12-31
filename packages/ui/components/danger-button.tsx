"use client"

import { cn } from "cn"

import { Button } from "@/components/button"

/** What opens a destructive confirmation outside a Danger zone: an outlined button with red text. */
export function DangerButton({ className, ...props }: Omit<React.ComponentProps<typeof Button>, "variant" | "size">) {
  return (
    <Button
      variant="outline"
      size="lg"
      className={cn("text-destructive", className as string | undefined)}
      {...props}
    />
  )
}
