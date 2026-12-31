"use client"

import { cn } from "cn"

import {
  AlertDialogAction as UiAlertDialogAction,
  AlertDialogCancel as UiAlertDialogCancel,
  AlertDialogContent as UiAlertDialogContent,
  AlertDialogTitle as UiAlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { useReturnFocus } from "@/hooks/use-return-focus"
import { wholeText } from "@/lib/utils"

export * from "@/components/ui/alert-dialog"

/** shadcn's alert dialog, shaped like our dialog, its two buttons as our Button draws them. */
export function AlertDialogContent({
  className,
  children,
  ...props
}: React.ComponentProps<typeof UiAlertDialogContent>) {
  const { popup, mark } = useReturnFocus()
  return (
    <UiAlertDialogContent
      className={cn("grid-cols-1 gap-4 rounded-lg", className as string | undefined)}
      {...popup}
      {...props}
    >
      {mark}
      {children}
    </UiAlertDialogContent>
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

/** One line, cut with an ellipsis, whole on hover. */
export function AlertDialogTitle({ className, ...props }: React.ComponentProps<typeof UiAlertDialogTitle>) {
  return (
    <UiAlertDialogTitle
      className={cn("max-w-full truncate", className as string | undefined)}
      title={wholeText(props.children as React.ReactNode)}
      {...props}
    />
  )
}
