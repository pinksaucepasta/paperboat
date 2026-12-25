import { cn } from "cn"

import {
  InputGroup as UiInputGroup,
  InputGroupAddon as UiInputGroupAddon,
  InputGroupInput as UiInputGroupInput,
} from "@/components/ui/input-group"

export * from "@/components/ui/input-group"

/** shadcn's input group at the controls' height, 32 px. */
export function InputGroup({ className, ...props }: React.ComponentProps<typeof UiInputGroup>) {
  return <UiInputGroup className={cn("h-8", className)} {...props} />
}

export function InputGroupAddon({
  align = "inline-start",
  className,
  ...props
}: React.ComponentProps<typeof UiInputGroupAddon>) {
  const edge = align === "inline-start" ? "pl-2.5" : align === "inline-end" ? "pr-2.5" : undefined
  return <UiInputGroupAddon align={align} className={cn("**:data-[slot=kbd]:rounded-sm", edge, className)} {...props} />
}

export function InputGroupInput({ className, ...props }: React.ComponentProps<typeof UiInputGroupInput>) {
  return <UiInputGroupInput className={cn("h-8 px-2.5 text-xs/relaxed", className as string | undefined)} {...props} />
}
