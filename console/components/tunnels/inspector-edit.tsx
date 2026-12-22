"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { headerEdits, headerLines, pathOf, type ReplayEdit } from "@/lib/inspector/capture"
import { InspectorError } from "@/lib/inspector/channel"
import type { Capture } from "@/lib/inspector/feed"
import { ErrorMessage } from "@/components/error-reference"
import { NativeSelect } from "@/components/native-select"
import type { Replay } from "@/components/tunnels/inspector-detail"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"

const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"]
const area = "max-h-64 overflow-auto font-mono text-code break-all md:text-code"

/** Edit and replay: the captured request, changed, to the same service. Only what changed is sent to the machine. */
export function EditReplay({ record, onReplay, onClose }: { record: Capture; onReplay: Replay; onClose: () => void }) {
  const path = pathOf(record.url)
  // A cut or binary body can't be edited as text; it is sent as it was.
  const editable =
    record.request_body_encoding !== "base64" &&
    (record.request_bytes === 0 || (record.request_body_state === "complete" && Boolean(record.request_body)))
  const captured = {
    method: record.method,
    path,
    headers: headerLines(record.request_headers),
    body: record.request_body ?? "",
  }
  const [draft, setDraft] = useState(captured)
  const set = (part: Partial<typeof captured>) => setDraft((current) => ({ ...current, ...part }))
  const run = useMutation({
    mutationFn: async () => {
      const edit: ReplayEdit = {}
      if (draft.method !== captured.method) edit.method = draft.method
      if (draft.path !== captured.path) edit.path = draft.path.trim()
      const headers = headerEdits(record.request_headers, draft.headers)
      if (Object.keys(headers).length) edit.headers = headers
      if (draft.body !== captured.body) edit.body = draft.body
      await onReplay(record.id, Object.keys(edit).length ? edit : undefined)
    },
    onSuccess: () => {
      toast.success("Replayed")
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !run.isPending && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Edit and replay</DialogTitle>
          <DialogDescription>
            Goes to the same service as the original. It’s a new request, so it can repeat what the first one did.
          </DialogDescription>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            run.mutate()
          }}
        >
          <div className="flex gap-2">
            <Field className="w-28 shrink-0 gap-1.5">
              <FieldLabel htmlFor="replay-method">Method</FieldLabel>
              <NativeSelect
                id="replay-method"
                value={draft.method}
                onChange={(event) => set({ method: event.target.value })}
              >
                {METHODS.map((method) => (
                  <option key={method}>{method}</option>
                ))}
              </NativeSelect>
            </Field>
            <Field className="min-w-0 flex-1 gap-1.5">
              <FieldLabel htmlFor="replay-path">Path and query</FieldLabel>
              <Input
                id="replay-path"
                className="h-9 font-mono text-code md:text-code"
                value={draft.path}
                onChange={(event) => set({ path: event.target.value })}
                spellCheck={false}
                autoComplete="off"
              />
            </Field>
          </div>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="replay-headers">Headers, one per line</FieldLabel>
            <Textarea
              id="replay-headers"
              className={area}
              value={draft.headers}
              onChange={(event) => set({ headers: event.target.value })}
              spellCheck={false}
            />
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="replay-body">Body</FieldLabel>
            {editable ? (
              <Textarea
                id="replay-body"
                className={area}
                value={draft.body}
                onChange={(event) => set({ body: event.target.value })}
                spellCheck={false}
              />
            ) : (
              <p className="text-sm text-muted-foreground">Sent as captured: it’s binary or too long to edit here.</p>
            )}
          </Field>
          {run.isError && (
            <p className="text-sm text-destructive" role="alert">
              {/* What was typed is refused: words are enough, a support reference is for our failures. */}
              {run.error instanceof InspectorError && (run.error.status === 0 || run.error.status >= 500) ? (
                <ErrorMessage error={run.error} />
              ) : (
                run.error.message
              )}
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" disabled={run.isPending} onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={run.isPending}>
              {run.isPending ? "Replaying…" : "Replay"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
