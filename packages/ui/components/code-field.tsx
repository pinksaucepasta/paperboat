"use client"

import { REGEXP_ONLY_DIGITS } from "input-otp"
import { useEffect, useId, useRef, useState } from "react"
import { FieldName, TextField } from "@/components/fields"
import { InputOTP, InputOTPGroup, InputOTPSlot } from "@/components/ui/input-otp"
import { TextButton } from "@/components/text-button"

const digits = 6
export const isCode = (text: string) => text.length === digits

/**
 * The code of an authenticator app, last in its form: the sixth digit sends the form, and a new `error` empties the
 * boxes for the next try (the form shows the error itself).
 */
export function CodeField({
  label = "6-digit code",
  value,
  onChange,
  error,
  recovery,
  autoFocus,
}: {
  label?: string
  value: string
  onChange: (value: string) => void
  error?: Error | null
  /** The server takes a recovery code here too. */
  recovery?: boolean
  autoFocus?: boolean
}) {
  const id = useId()
  const input = useRef<HTMLInputElement>(null)
  const [chosen, setChosen] = useState<"recovery" | "app">()
  useEffect(() => {
    if (!error || chosen === "recovery") return
    onChange("")
    input.current?.focus()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once for each failure
  }, [error])
  const other = (to: "recovery" | "app", text: string) => (
    <TextButton
      className="self-start text-xs text-muted-foreground hover:text-foreground hover:underline"
      onClick={() => {
        onChange("")
        setChosen(to)
      }}
    >
      {text}
    </TextButton>
  )
  if (chosen === "recovery")
    return (
      <div className="flex flex-col gap-1.5">
        <TextField
          label="Recovery code"
          autoComplete="off"
          spellCheck={false}
          required
          autoFocus
          value={value}
          onChange={onChange}
        />
        {other("app", "Use the code from your app")}
      </div>
    )
  return (
    <div className="flex flex-col gap-1.5">
      <FieldName htmlFor={id}>{label}</FieldName>
      <InputOTP
        ref={input}
        id={id}
        maxLength={digits}
        minLength={digits}
        required
        pattern={REGEXP_ONLY_DIGITS}
        inputMode="numeric"
        autoComplete="one-time-code"
        autoFocus={autoFocus || chosen === "app"}
        value={value}
        onChange={onChange}
        pasteTransformer={(text) => text.replace(/\D/g, "")}
        onComplete={() => input.current?.form?.requestSubmit()}
      >
        <InputOTPGroup className="w-full">
          {Array.from({ length: digits }, (_, index) => (
            <InputOTPSlot
              key={index}
              index={index}
              className="aspect-square size-auto w-1/6 font-mono text-2xl leading-none font-semibold [&_.animate-caret-blink]:h-6"
            />
          ))}
        </InputOTPGroup>
      </InputOTP>
      {recovery && other("recovery", "Use a recovery code")}
    </div>
  )
}
