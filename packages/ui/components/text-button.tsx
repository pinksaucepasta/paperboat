"use client"

import { cn } from "cn"

import { Button } from "@/components/button"

/** shadcn's link button inside a line of text, a chip or a field: no box of its own, the size and colour around it. */
export function TextButton({ className, ...props }: Omit<React.ComponentProps<typeof Button>, "variant" | "size">) {
  return (
    <Button
      variant="link"
      data-text-button
      className={cn(
        "inline-block h-auto shrink rounded-sm border-0 p-0 text-[length:inherit] leading-[inherit] font-[number:inherit] whitespace-normal text-inherit select-auto hover:no-underline active:not-aria-[haspopup]:translate-y-0",
        className as string | undefined,
      )}
      {...props}
    />
  )
}
