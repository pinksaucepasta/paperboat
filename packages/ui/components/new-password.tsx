import { TextField } from "@/components/fields"

/** The shortest password the server takes. */
const passwordMin = 12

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
    <TextField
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
