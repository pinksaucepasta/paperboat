import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/label"
import { writeToolsets } from "@/lib/mcp-agents"

/** What an agent may do beyond reading, one row each: the same rows when it connects and later in Settings. */
export function AgentPermissions({
  held,
  onChange,
  disabled,
}: {
  held: readonly string[]
  onChange: (held: string[]) => void
  disabled: boolean
}) {
  return (
    <fieldset className="flex flex-col gap-3 text-sm" disabled={disabled}>
      <legend className="sr-only">Permissions</legend>
      {writeToolsets.map((set) => (
        <Label key={set.id} className="cursor-pointer items-start gap-3">
          <Checkbox
            className="mt-0.5"
            checked={held.includes(set.id)}
            disabled={disabled}
            onCheckedChange={(on) => onChange(on ? [...held, set.id] : held.filter((id) => id !== set.id))}
          />
          <span className="min-w-0">
            <span className="block font-medium">{set.title}</span>
            <span className="block text-muted-foreground">{set.allows}</span>
          </span>
        </Label>
      ))}
    </fieldset>
  )
}
