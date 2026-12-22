"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useRouter } from "next/navigation"
import { toast } from "sonner"
import { ApiError, useWorkspace } from "@/lib/api"
import { addressParts, makePermanent, previewQuery, tunnelKeys, type Preview } from "@/lib/tunnels"
import { nameProblem } from "@/components/tunnels/tunnel-rename"
import { ErrorMessage } from "@/components/error-reference"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { useShellState } from "@/lib/use-shell-state"

/** Turns a live preview into a tunnel, from its row or its page, and opens the tunnel. */
export function MakePermanentDialog({ preview, onClose }: { preview: Preview; onClose: () => void }) {
  const queryClient = useQueryClient()
  const router = useRouter()
  const workspace = useWorkspace()
  const [name, setName] = useShellState("tunnels/make-permanent.tsx:name", addressParts(preview.endpoint).label)
  const final = name.trim()
  const save = useMutation({
    mutationFn: (name: string) => makePermanent(preview.id, name),
    onSuccess: (tunnel, name) => {
      // The preview's own page follows its tunnel_id to the tunnel, replacing itself; a list opens it.
      const listed = window.location.pathname !== `/previews/${encodeURIComponent(preview.id)}`
      queryClient.setQueryData(previewQuery(preview.id).queryKey, { ...preview, tunnel_id: tunnel })
      toast.success(`${name} is permanent`)
      onClose()
      if (listed) router.push(`/tunnels/${encodeURIComponent(tunnel)}`)
      void queryClient.invalidateQueries({ queryKey: tunnelKeys.previews(workspace?.id ?? "") })
      void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    },
  })
  const taken = save.error instanceof ApiError && save.error.code === "tunnel_name_conflict"
  // A name in use is about the name that was sent, not one typed since.
  const problem = nameProblem(final) ?? (taken && save.variables === final ? <ErrorMessage error={save.error} /> : undefined)
  return (
    <Dialog open onOpenChange={(next) => !next && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Make permanent</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!nameProblem(final)) save.mutate(final)
          }}
        >
          <Field data-invalid={Boolean(problem)} className="gap-1.5">
            <FieldLabel htmlFor="permanent-name">Name</FieldLabel>
            <Input
              id="permanent-name"
              autoFocus
              value={name}
              onChange={(event) => setName(event.target.value)}
              aria-invalid={Boolean(problem)}
              autoComplete="off"
              spellCheck={false}
            />
            {problem && <FieldError>{problem}</FieldError>}
            <p className="text-xs text-muted-foreground">
              The address, access and domains stay. Only the time limit goes.
            </p>
          </Field>
          {isLimitReached(save.error) ? (
            <LimitReached error={save.error} />
          ) : (
            save.isError &&
            !taken && (
              <p className="text-sm text-destructive" role="alert">
                <ErrorMessage error={save.error} />
              </p>
            )
          )}
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={Boolean(nameProblem(final)) || save.isPending}>
              {save.isPending ? "Making permanent…" : "Make permanent"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
