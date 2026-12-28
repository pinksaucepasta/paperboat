"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { configWarningQuery } from "@/lib/config-sync"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/dialog"
import { ErrorMessage } from "@/components/error-reference"
import { Skeleton } from "@/components/ui/skeleton"

/** The server's own wording of what syncing means, then the button that accepts it. */
export function SyncTerms(props: {
  machineId: string
  alias: string
  action: string
  pending: string
  accept: (warningRevision: string) => Promise<unknown>
  onClose: () => void
  onDone: () => void
}) {
  const { machineId, alias, action, pending, onClose, onDone } = props
  const warning = useQuery(configWarningQuery(machineId))
  const accept = useMutation({
    mutationFn: () => props.accept(warning.data!.revision),
    onSuccess: () => {
      onClose()
      onDone()
    },
  })
  const facts = warning.data
    ? [
        warning.data.repository_visibility,
        warning.data.history_retention,
        warning.data.access_consequence,
        warning.data.offline_behavior,
        warning.data.disable_action,
      ]
    : []
  return (
    <Dialog open onOpenChange={(open) => !open && !accept.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Sync {alias}’s config</DialogTitle>
        <div className="flex flex-col gap-2 text-sm text-muted-foreground">
          {warning.isError ? (
            <p className="text-destructive">
              <ErrorMessage error={warning.error} />
            </p>
          ) : !warning.data ? (
            Array.from({ length: 4 }, (_, index) => <Skeleton key={index} className="my-0.5 h-4 w-full" />)
          ) : (
            facts.map((fact) => <p key={fact}>{fact}</p>)
          )}
        </div>
        {accept.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={accept.error} />
          </p>
        )}
        <DialogFooter>
          <Button variant="outline" size="lg" onClick={onClose} disabled={accept.isPending}>
            Cancel
          </Button>
          <Button size="lg" disabled={!warning.data || accept.isPending} onClick={() => accept.mutate()}>
            {accept.isPending ? pending : action}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
