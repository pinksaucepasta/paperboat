"use client"

import { useId } from "react"
import { NativeSelect } from "@/components/native-select"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"

/** A field of an action form: its label, the control and one muted hint. */
function Labelled({ id, label, optional, hint, children }: { id: string; label: string; optional?: boolean; hint?: string; children: React.ReactNode }) {
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={id} className="w-full justify-between">
        {label}
        {optional && <span className="font-normal text-muted-foreground">Optional</span>}
      </FieldLabel>
      {children}
      {hint && <p id={`${id}-hint`} className="text-xs text-muted-foreground">{hint}</p>}
    </Field>
  )
}

export function TextField({ label, value, onChange, hint, optional, ...rest }: { label: string; value: string; onChange: (v: string) => void; hint?: string; optional?: boolean } & Omit<React.ComponentProps<typeof Input>, "onChange" | "value">) {
  const id = useId()
  return (
    <Labelled id={id} label={label} optional={optional} hint={hint}>
      <Input id={id} value={value} onChange={(e) => onChange(e.target.value)} aria-describedby={hint ? `${id}-hint` : undefined} {...rest} />
    </Labelled>
  )
}

export function SelectField({ label, value, onChange, options, hint, disabled }: { label: string; value: string; onChange: (v: string) => void; options: [string, string][]; hint?: string; disabled?: boolean }) {
  const id = useId()
  return (
    <Labelled id={id} label={label} hint={hint}>
      <NativeSelect id={id} aria-describedby={hint ? `${id}-hint` : undefined} value={value} disabled={disabled} onChange={(e) => onChange(e.target.value)}>
        {options.map(([v, text]) => (
          <option key={v} value={v}>{text}</option>
        ))}
      </NativeSelect>
    </Labelled>
  )
}
