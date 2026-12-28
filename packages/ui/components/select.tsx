"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { cn } from "cn"

import {
  Select as UiSelect,
  SelectContent as UiSelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectSeparator,
  SelectTrigger as UiSelectTrigger,
  SelectValue as UiSelectValue,
} from "@/components/ui/select"

export { SelectGroup, SelectItem, SelectLabel, SelectSeparator }

export const Select = UiSelect

export type SelectOption = {
  value: string
  label: string
  disabled?: boolean
}

/** shadcn's select trigger at the controls' height (32 px), single-line, with our fields' caret. */
export function SelectTrigger({ className, children, ...props }: React.ComponentProps<typeof UiSelectTrigger>) {
  return (
    <UiSelectTrigger
      className={cn(
        "h-8 w-full min-w-0 px-2.5 text-xs/relaxed data-[size=default]:h-8 *:data-[slot=select-value]:min-w-0 *:data-[slot=select-value]:truncate dark:hover:bg-input/30 [&>svg]:hidden",
        className as string | undefined,
      )}
      {...props}
    >
      {children}
      <span aria-hidden className="pointer-events-none flex shrink-0 items-center text-muted-foreground">
        <CaretUpDownIcon className="size-3.5" />
      </span>
    </UiSelectTrigger>
  )
}

/** Single-line selected label that truncates cleanly inside narrow triggers. */
export function SelectValue({ className, ...props }: React.ComponentProps<typeof UiSelectValue>) {
  return <UiSelectValue className={cn("min-w-0 truncate", className as string | undefined)} {...props} />
}

/** Popup bounded to the viewport width so 360 px screens never overflow. */
export function SelectContent({
  align = "start",
  alignItemWithTrigger = false,
  className,
  ...props
}: React.ComponentProps<typeof UiSelectContent>) {
  return (
    <UiSelectContent
      align={align}
      alignItemWithTrigger={alignItemWithTrigger}
      className={cn("w-max max-w-[calc(100vw-2rem)] min-w-(--anchor-width)", className as string | undefined)}
      {...props}
    />
  )
}

/** Convenience wrapper for a flat list of options using the official shadcn Select. */
export function SimpleSelect({
  id,
  name,
  "aria-label": ariaLabel,
  value,
  onValueChange,
  options,
  placeholder,
  disabled,
  className,
}: {
  id?: string
  name?: string
  "aria-label"?: string
  value: string | null
  onValueChange: (value: string) => void
  options: readonly SelectOption[]
  placeholder?: string
  disabled?: boolean
  className?: string
}) {
  return (
    <Select
      name={name}
      value={value}
      disabled={disabled}
      items={options}
      onValueChange={(next) => {
        if (typeof next === "string") onValueChange(next)
      }}
    >
      <SelectTrigger id={id} aria-label={ariaLabel} className={className}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        {options.map((option) => (
          <SelectItem key={option.value} value={option.value} disabled={option.disabled}>
            {option.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
