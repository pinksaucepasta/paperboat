"use client"

import { cn } from "cn"

import {
  AlertDialogAction as UiAlertDialogAction,
  AlertDialogCancel as UiAlertDialogCancel,
  AlertDialogContent as UiAlertDialogContent,
} from "@/components/ui/alert-dialog"

export * from "@/components/ui/alert-dialog"

/** shadcn's alert dialog, shaped like our dialog, its two buttons as our Button draws them. */
export function AlertDialogContent({ className, ...props }: React.ComponentProps<typeof UiAlertDialogContent>) {
  return (
    <UiAlertDialogContent className={cn("grid-cols-1 gap-4 rounded-lg", className as string | undefined)} {...props} />
  )
}

export function AlertDialogAction({
  size = "lg",
  className,
  ...props
}: React.ComponentProps<typeof UiAlertDialogAction>) {
  return (
    <UiAlertDialogAction size={size} className={cn("bg-clip-border", className as string | undefined)} {...props} />
  )
}

export function AlertDialogCancel({
  variant = "outline",
  size = "lg",
  className,
  ...props
}: React.ComponentProps<typeof UiAlertDialogCancel>) {
  return (
    <UiAlertDialogCancel
      variant={variant}
      size={size}
      className={cn("bg-clip-border", variant === "outline" && "border-input", className as string | undefined)}
      {...props}
    />
  )
}
