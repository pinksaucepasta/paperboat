"use client"

import { createContext, useContext } from "react"
import { cn } from "cn"

import { ToggleGroup as UiToggleGroup, ToggleGroupItem as UiToggleGroupItem } from "@/components/ui/toggle-group"

const Segmented = createContext(false)

/** shadcn's toggle group at 32 px, with "segmented": the choice in a form, a full-width track with the pressed one raised. */
export function ToggleGroup({
  variant,
  size = "lg",
  className,
  ...props
}: Omit<React.ComponentProps<typeof UiToggleGroup>, "variant"> & { variant?: "default" | "outline" | "segmented" }) {
  const segmented = variant === "segmented"
  return (
    <Segmented.Provider value={segmented}>
      <UiToggleGroup
        variant={segmented ? "default" : variant}
        size={size}
        className={cn(
          segmented &&
            "grid h-8 w-full auto-cols-fr grid-flow-col items-stretch gap-0.5 border border-input bg-input/20 p-0.5 dark:bg-input/30 [&>button]:h-auto",
          className as string | undefined,
        )}
        {...props}
      />
    </Segmented.Provider>
  )
}

export function ToggleGroupItem({ className, ...props }: React.ComponentProps<typeof UiToggleGroupItem>) {
  const segmented = useContext(Segmented)
  return (
    <UiToggleGroupItem
      className={cn(
        "text-xs/relaxed data-pressed:bg-foreground/10 data-pressed:text-foreground",
        segmented &&
          "h-auto min-w-0 shrink rounded-[calc(var(--radius-md)-3px)] border border-transparent px-0 text-muted-foreground hover:bg-foreground/5 data-pressed:border-foreground/20 data-pressed:bg-background data-pressed:shadow-xs dark:data-pressed:bg-foreground/15",
        className as string | undefined,
      )}
      {...props}
    />
  )
}
