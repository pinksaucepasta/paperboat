"use client"

import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import { patchTunnel, type Tunnel } from "@/lib/tunnels"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { TitleInPlace } from "@/components/in-place"

/** The server's rule (tunnelv1 validateTunnelName): 1–63 of letters, digits, ".", "_", "-", not starting with punctuation. */
const namePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/

export function nameProblem(name: string) {
  if (!name) return "Enter a name."
  if (!namePattern.test(name))
    return "Letters, numbers, dots, dashes and underscores. Up to 63, starting with a letter or number."
}

/** Only the name changes; the address stays. */
async function renameTunnel(queryClient: QueryClient, tunnel: Tunnel, name: string) {
  await patchTunnel(tunnel, { name })
  await queryClient.invalidateQueries({ queryKey: ["tunnels"] })
  await queryClient.invalidateQueries({ queryKey: ["tunnel", tunnel.id] })
}

function useRename(tunnel: Tunnel, onDone: () => void) {
  const queryClient = useQueryClient()
  const [name, setName] = useShellState("tunnels/tunnel-rename.tsx:name", tunnel.name)
  const final = name.trim()
  const problem = final === tunnel.name ? undefined : nameProblem(final)
  const save = useMutation({
    mutationFn: () => renameTunnel(queryClient, tunnel, final),
    onSuccess: onDone,
  })
  const submit = () => {
    if (final === tunnel.name) return onDone()
    if (!problem) save.mutate()
  }
  return {
    name,
    setName,
    problem: problem ?? (save.isError ? <ErrorMessage error={save.error} /> : undefined),
    save,
    submit,
  }
}

/** The tunnel's name on its page, edited in place (DESIGN.md: hovering shows a pencil). */
export function TunnelTitle({ tunnel, dot }: { tunnel: Tunnel; dot?: React.ReactNode }) {
  const queryClient = useQueryClient()
  return (
    <TitleInPlace
      name={tunnel.name}
      after={dot}
      capitals
      problem={nameProblem}
      save={(name) => renameTunnel(queryClient, tunnel, name)}
    />
  )
}

/** "Rename…" from the list's row menu: the same edit as a dialog. */
export function RenameTunnelDialog({ tunnel, onClose }: { tunnel: Tunnel; onClose: () => void }) {
  const edit = useRename(tunnel, onClose)
  return (
    <Dialog open onOpenChange={(next) => !next && !edit.save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Rename {tunnel.name}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            edit.submit()
          }}
        >
          <Field data-invalid={Boolean(edit.problem)} className="gap-1.5">
            <FieldLabel htmlFor="tunnel-rename">Name</FieldLabel>
            <Input
              id="tunnel-rename"
              autoFocus
              value={edit.name}
              onChange={(event) => edit.setName(event.target.value)}
              aria-invalid={Boolean(edit.problem)}
              autoComplete="off"
              spellCheck={false}
            />
            {edit.problem ? (
              <FieldError>{edit.problem}</FieldError>
            ) : (
              <p className="text-xs text-muted-foreground">The address stays the same.</p>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={edit.save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={edit.save.isPending}>
              {edit.save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
