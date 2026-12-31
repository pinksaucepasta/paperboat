"use client"

import { useMutation } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useState } from "react"
import { InspectorError } from "@/lib/inspector/channel"
import { changedHeaders, draftOf, editableBody, editOf, signatureOfEdit, type Draft } from "@/lib/inspector/edit"
import { schemeNames, unsignable } from "@/lib/inspector/signature"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { Input } from "@/components/input"
import { Label } from "@/components/label"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { SimpleSelect } from "@/components/select"
import { TextButton } from "@/components/text-button"
import { Fold } from "@/components/tunnels/inspector-body"
import type { Replay } from "@/components/tunnels/inspector-detail"
import { SecretField, type Secrets } from "@/components/tunnels/inspector-signature"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { headerLines } from "@/lib/inspector/capture"
import { orReload } from "@/lib/load-later"
import { useNow } from "@/lib/use-now"

const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"]

const Editor = dynamic(
  orReload(() => import("@/components/tunnels/inspector-editor")),
  { ssr: false, loading: () => <Skeleton className="h-24 w-full" /> },
)

/** Edit and replay, in the place of the request: only what changed is sent to the machine, to the same service. */
export function EditReplay({
  draft,
  onDraft,
  onReplay,
  secrets,
  onSecrets,
  head,
}: {
  draft: Draft
  /** Nothing gives the edit up. */
  onDraft: (draft?: Draft) => void
  onReplay: Replay
  secrets: Secrets
  onSecrets: (secrets: Secrets) => void
  /** The request's title line around these buttons. */
  head: (buttons: React.ReactNode) => React.ReactNode
}) {
  const { record } = draft
  const now = useNow(30_000)
  const [captured] = useState(() => draftOf(record))
  // Counts the resets: the body's editor keeps its own text and starts again with a new one.
  const [body, setBody] = useState(0)
  const signature = now ? signatureOfEdit(draft, now) : undefined
  // Once the body is another one, it is all here to be signed.
  const canSign = signature && (draft.body !== captured.body || !unsignable(record))
  const secret = (signature && canSign && secrets[signature.scheme]) || ""
  const run = useMutation({
    mutationFn: async () => onReplay(record.id, await editOf(draft, secret)),
  })
  const set = (part: Partial<Draft>) => {
    // The refusal was about what is being changed now.
    if (run.isError) run.reset()
    onDraft({ ...draft, ...part })
  }
  const headers = changedHeaders(draft)
  const lines = captured.headers ? captured.headers.split("\n").length : 0
  return (
    // Not a form: a browser would offer to save the signing secret with it.
    <div className="flex flex-col gap-3">
      {head(
        <>
          <Button type="button" variant="outline" disabled={run.isPending} onClick={() => onDraft()}>
            Cancel
          </Button>
          <Button type="button" disabled={run.isPending} onClick={() => run.mutate()}>
            {run.isPending ? "Sending…" : "Send"}
          </Button>
        </>,
      )}
      <PageTabs
        id="request"
        label="Request"
        tabs={[{ id: "edit", title: "Edit and replay" }]}
        value="edit"
        onChange={() => {}}
      />
      <div {...tabPanelProps("edit", "request")} className="flex flex-col gap-3">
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
        <div className="flex gap-2">
          <SimpleSelect
            aria-label="Method"
            name="method"
            className="w-26 shrink-0"
            value={draft.method}
            onValueChange={(method) => set({ method })}
            options={[...new Set([record.method, ...METHODS])].map((method) => ({ value: method, label: method }))}
          />
          <Input
            id="replay-path"
            aria-label="Path and query"
            className="min-w-0 flex-1 font-mono"
            value={draft.path}
            onChange={(event) => set({ path: event.target.value })}
            onKeyDown={(event) => event.key === "Enter" && !run.isPending && run.mutate()}
            spellCheck={false}
            autoCapitalize="none"
            autoComplete="off"
          />
        </div>
        {(draft.method !== captured.method || draft.path !== captured.path) && (
          <p className="truncate text-xs text-muted-foreground" title={captured.path} data-replay-was>
            Was {captured.method} {captured.path}
          </p>
        )}
        <div className="flex flex-col gap-1.5">
          <div className="flex h-6 items-center gap-2 text-sm">
            <span className="font-medium">Body</span>
            {draft.body !== captured.body && (
              <>
                <span className="text-muted-foreground">changed</span>
                <TextButton
                  className="ml-auto text-muted-foreground hover:text-foreground"
                  onClick={() => {
                    set({ body: captured.body })
                    setBody(body + 1)
                  }}
                >
                  Undo changes
                </TextButton>
              </>
            )}
          </div>
          {editableBody(record) ? (
            <Editor
              key={body}
              label="Body"
              initial={draft.body}
              original={captured.body}
              highlight={/^\s*[[{]/.test(captured.body)}
              onChange={(text) => set({ body: text })}
            />
          ) : (
            <p className="text-sm text-muted-foreground">Sent as captured: it’s binary or wasn’t kept in full.</p>
          )}
        </div>
        {signature && (
          <div className="flex flex-col gap-2 text-sm" data-replay-signature={signature.problem}>
            <p role="status">
              {draft.sign && secret
                ? `It gets a new ${schemeNames[signature.scheme]} signature when it’s sent.`
                : signature.problem === "changed"
                  ? `The ${schemeNames[signature.scheme]} signature won’t match this edit.`
                  : `The ${schemeNames[signature.scheme]} signature is over 5 minutes old, so the service may refuse it.`}
            </p>
            {canSign && (
              <Label className="flex items-center gap-2 self-start">
                <Checkbox checked={draft.sign} onCheckedChange={(sign) => set({ sign })} />
                Sign it again
              </Label>
            )}
            {canSign && draft.sign && (
              <SecretField
                scheme={signature.scheme}
                secrets={secrets}
                onChange={(next) => {
                  if (run.isError) run.reset()
                  onSecrets(next)
                }}
              />
            )}
          </div>
        )}
        <Fold title="Headers" detail={`${lines}, ${headers || "none"} changed`}>
          <Editor
            label="Headers, one per line"
            initial={draft.headers}
            original={headerLines(record.request_headers)}
            highlight={false}
            onChange={(text) => set({ headers: text })}
          />
        </Fold>
      </div>
    </div>
  )
}
