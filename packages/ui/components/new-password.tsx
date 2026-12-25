import { TextField } from "@/components/fields"

/** The shortest password the server takes, for customers and operators alike (server/internal/credentials MinPassword). */
export const passwordMin = 12
export const passwordRule = `${passwordMin} or more characters.`

export function NewPassword({
  label = "Password",
  ...rest
}: { value: string; onChange: (value: string) => void } & Partial<React.ComponentProps<typeof TextField>>) {
  return (
    <TextField
      label={label}
      type="password"
      autoComplete="new-password"
      required
      minLength={passwordMin}
      hint={passwordRule}
      {...rest}
    />
  )
}
