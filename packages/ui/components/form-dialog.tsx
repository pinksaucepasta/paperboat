"use client"

import { useMutation } from "@tanstack/react-query"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Failed } from "@/components/error-reference"

/** A dialog with a few fields that are sent together. It closes when `run` is through, unless that says false. */
export function FormDialog({
  title,
  action,
  pending,
  run,
  close,
  valid,
  destructive,
  children,
}: {
  title: string
  action: string
  pending: string
  run: () => Promise<unknown>
  close: () => void
  valid: boolean
  destructive?: boolean
  /** The fields; a code field needs to know what failed. */
  children: (error: Error | null) => React.ReactNode
}) {
  const submit = useMutation({ mutationFn: run })
  return (
    <Dialog open onOpenChange={(next) => !next && !submit.isPending && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            submit.mutate(undefined, { onSuccess: (done) => done !== false && close() })
          }}
        >
          {children(submit.error)}
          <Failed error={submit.error} />
          <DialogFooter>
            <Button type="button" size="lg" variant="outline" disabled={submit.isPending} onClick={close}>
              Cancel
            </Button>
            <Button
              type="submit"
              size="lg"
              variant={destructive ? "destructive" : "default"}
              disabled={!valid || submit.isPending}
            >
              {submit.isPending ? pending : action}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
