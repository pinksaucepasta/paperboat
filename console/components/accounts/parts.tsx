"use client"

import { useId } from "react"
import { BrandScreen } from "@/components/brand-screen"
import { ErrorMessage } from "@/components/error-reference"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"

/** The shortest password the server takes. */
export const passwordMin = 12

/** A sign-in step: its title and form on a card, on the brand screen. */
export function AccountCard({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <BrandScreen home={false}>
      <div className="flex w-full max-w-sm flex-col gap-4 self-center rounded-xl bg-background p-6 text-foreground shadow-lg">
        <h1 className="font-heading text-xl font-semibold tracking-tight">{title}</h1>
        {children}
      </div>
    </BrandScreen>
  )
}

export function TextInput({
  label,
  value,
  onChange,
  hint,
  ...rest
}: { label: string; value: string; onChange: (value: string) => void; hint?: string } & Omit<
  React.ComponentProps<typeof Input>,
  "value" | "onChange"
>) {
  const id = useId()
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Input id={id} value={value} onChange={(event) => onChange(event.target.value)} {...rest} />
      {hint && <p className="text-xs text-muted-foreground">{hint}</p>}
    </Field>
  )
}

export function NewPassword({
  value,
  onChange,
  label = "Password",
}: {
  value: string
  onChange: (value: string) => void
  label?: string
}) {
  return (
    <TextInput
      label={label}
      type="password"
      autoComplete="new-password"
      required
      minLength={passwordMin}
      value={value}
      onChange={onChange}
      hint={`${passwordMin} or more characters.`}
    />
  )
}

export function Failed({ error }: { error: Error | null }) {
  if (!error) return null
  return (
    <p role="alert" className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )
}
