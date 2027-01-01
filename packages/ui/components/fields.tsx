"use client"

import { useId } from "react"
import { Choice, type Option } from "@/components/choice"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { Textarea } from "@/components/ui/textarea"
import { formatTimeZoneHint } from "@/lib/format"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"
import { cleanInput } from "@/lib/lowercase"

/** A field's label. An optional field says so at the right of it, the same way everywhere. */
export function FieldName({
  optional,
  children,
  ...props
}: React.ComponentProps<typeof FieldLabel> & { optional?: boolean }) {
  return (
    <FieldLabel {...props} className="w-full justify-between">
      <span>{children}</span>
      {optional && <span className="font-normal text-muted-foreground">Optional</span>}
    </FieldLabel>
  )
}

/** Small muted note telling the viewer which time zone a `datetime-local` field uses at that date. */
export function TimeZoneHint({ value, className }: { value?: string; className?: string }) {
  const now = useNow()
  if (!now) return null
  return <span className={cn("text-xs text-muted-foreground", className)}>{formatTimeZoneHint(value, now)}</span>
}

/** A field of a form: its label, the control and one muted hint. */
function Labelled({
  id,
  label,
  optional,
  hint,
  wrong,
  extra,
  children,
}: {
  id: string
  label: React.ReactNode
  optional?: boolean
  hint?: React.ReactNode
  wrong?: boolean
  extra?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <Field className="gap-1.5">
      <FieldName htmlFor={id} optional={optional}>
        {label}
      </FieldName>
      {children}
      {hint && (
        <p id={`${id}-hint`} className={cn("text-xs", wrong ? "text-destructive" : "text-muted-foreground")}>
          {hint}
        </p>
      )}
      {extra}
    </Field>
  )
}

type Common = {
  label: React.ReactNode
  hint?: React.ReactNode
  /** The hint says what is wrong. */ wrong?: boolean
  optional?: boolean
}

export function TextField({
  label,
  value,
  onChange,
  hint,
  wrong,
  optional,
  lowercase,
  ...rest
}: Common & { value: string; onChange: (v: string) => void; lowercase?: boolean } & Omit<
    React.ComponentProps<typeof Input>,
    "onChange" | "value"
  >) {
  const made = useId()
  const id = rest.id ?? made
  return (
    <Labelled
      id={id}
      label={label}
      optional={optional}
      hint={hint}
      wrong={wrong}
      extra={rest.type === "datetime-local" ? <TimeZoneHint value={value} /> : undefined}
    >
      <Input
        id={id}
        value={value}
        onChange={(e) => onChange(lowercase ? cleanInput(e.target) : e.target.value)}
        autoCapitalize={lowercase ? "none" : undefined}
        aria-invalid={wrong}
        aria-describedby={hint ? `${id}-hint` : undefined}
        {...rest}
      />
    </Labelled>
  )
}

export function LongField({
  label,
  value,
  onChange,
  hint,
  wrong,
  optional,
  ...rest
}: Common & { value: string; onChange: (v: string) => void } & Omit<
    React.ComponentProps<typeof Textarea>,
    "onChange" | "value"
  >) {
  const made = useId()
  const id = rest.id ?? made
  return (
    <Labelled id={id} label={label} optional={optional} hint={hint} wrong={wrong}>
      <Textarea
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={wrong}
        aria-describedby={hint ? `${id}-hint` : undefined}
        {...rest}
      />
    </Labelled>
  )
}

export function ChoiceField({
  label,
  hint,
  wrong,
  value,
  options,
  onChange,
  disabled,
}: Common & { label: string; value: string; options: Option[]; onChange: (v: string) => void; disabled?: boolean }) {
  const id = useId()
  return (
    <Labelled id={id} label={label} hint={hint} wrong={wrong}>
      <Choice field name={id} title={label} value={value} options={options} onChange={onChange} disabled={disabled} />
    </Labelled>
  )
}

/** Value and label pairs as a Choice takes them. */
export const optionsOf = (names: Record<string, string>): Option[] =>
  Object.entries(names).map(([value, label]) => ({ value, label }))

/** An `<input type="datetime-local">` value as the server's time: "" when empty, undefined when it is not in the future. */
export function futureTime(local: string, now: number): string | undefined {
  if (!local) return ""
  const at = Date.parse(local)
  return Number.isNaN(at) || at <= now ? undefined : new Date(at).toISOString()
}

/** Until when something holds: an optional time in the future. */
export function UntilField({
  value,
  onChange,
  now,
  forever,
}: {
  value: string
  onChange: (v: string) => void
  now: number
  /** What an empty field means. */ forever: string
}) {
  const wrong = futureTime(value, now) === undefined
  return (
    <TextField
      label="Until"
      optional
      type="datetime-local"
      value={value}
      onChange={onChange}
      wrong={wrong}
      hint={wrong ? "Pick a time in the future." : forever}
    />
  )
}
