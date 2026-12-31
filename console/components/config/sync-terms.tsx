"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { configWarningQuery, replacesText, warningText } from "@/lib/config-sync"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/dialog"
import { ErrorMessage } from "@/components/error-reference"
import { SentenceSkeleton } from "@/components/skeletons"

/** The server's own wording of what syncing means, then the button that accepts it. */
export function SyncTerms(props: {
  machineId: string
  alias: string
  /** The repository being chosen in the form, if not the machine's current assignment. */
  repository?: string
  repositoryId?: string
  repositoryBranch?: string
  /** The machine's currently assigned repository name, if it already syncs. */
  currentRepository?: string
  /** The direction chosen in the form: accepting writes it into this machine's config file. */
  mode?: string
  action: string
  pending: string
  accept: (warningRevision: string) => Promise<unknown>
  onClose: () => void
  onDone: () => void
}) {
  const { machineId, alias, repository, currentRepository, action, pending, onClose, onDone } = props
  const warning = useQuery(configWarningQuery(machineId))
  const from = warning.data?.syncs_from
  const replaced = repository && from && props.repositoryId !== from.repository_id ? from : undefined
  const accept = useMutation({
    mutationFn: () => props.accept(warning.data!.revision),
    onSuccess: () => {
      onClose()
      onDone()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !accept.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Sync {alias}’s config</DialogTitle>
        <div className="flex flex-col gap-2 text-sm text-muted-foreground">
          {replaced && <p>{replacesText(alias, replaced, { name: repository!, branch: props.repositoryBranch })}</p>}
          {warning.isError ? (
            <p className="text-destructive">
              <ErrorMessage error={warning.error} />
            </p>
          ) : !warning.data ? (
            <p>
              <SentenceSkeleton>
                The files you choose are kept in this repository, and everyone who can read it can read them too.
              </SentenceSkeleton>
            </p>
          ) : (
            <p>{warningText(warning.data.text, repository, currentRepository)}</p>
          )}
          {props.mode && <p>The direction you chose is written into {alias}’s config file.</p>}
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
