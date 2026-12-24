import { cn } from "cn"

import { Input as UiInput } from "@/components/ui/input"

/** shadcn's input at the controls' height, 32 px. */
export function Input({ className, ...props }: React.ComponentProps<typeof UiInput>) {
  return <UiInput className={cn("h-8 px-2.5 text-xs/relaxed", className as string | undefined)} {...props} />
}
