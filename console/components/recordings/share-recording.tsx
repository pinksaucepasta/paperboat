"use client"

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useApiQuery, type Schemas } from "@/lib/api"
import { recordingMessage } from "@/lib/recordings"
import {
  createShare,
  openShareLink,
  refusals,
  shareLink,
  shareQuery,
  shareTerms,
  stopShare,
  updateShare,
  type RecordingShare,
  type ShareState,
} from "@/lib/recording-share"
import { useTimeFormat } from "@/lib/use-time-format"
import { AccessList } from "@/components/access-list"
import { Choice, ChoiceText } from "@/components/choice"
import { CopyRow } from "@/components/copy-button"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { ErrorMessage } from "@/components/error-reference"
import { useVaultUnlocked } from "@/components/recordings/recording-names"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { DropdownMenuItem } from "@/components/dropdown-menu"
import { Field, FieldLabel } from "@/components/ui/field"
import { audiences } from "@/components/tunnels/free-browser-gate"
import { Skeleton } from "@/components/ui/skeleton"

type Audience = RecordingShare["audience"]
type Terms = { audience: Audience; emails: string[]; seconds?: number }

/** Shares one recording by link: who can open it, when it ends, the link, and stopping it. A live share's changes apply at once. */
export function ShareRecordingDialog({ id, title, onClose }: { id: string; title: string; onClose: () => void }) {
  const state = useApiQuery(shareQuery(id))
  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent
        className="gap-4 sm:max-w-md"
        data-recording-share={state.data ? (state.data.share ? "live" : "new") : undefined}
      >
        <DialogHeader>
          <DialogTitle className="line-clamp-2 pr-8 wrap-anywhere">Share {title}</DialogTitle>
        </DialogHeader>
        <p className="text-sm text-muted-foreground">Viewers see everything shown in the recording.</p>
        {state.data?.share ? (
          <Live id={id} state={state.data} share={state.data.share} onClose={onClose} />
        ) : state.data ? (
          <New id={id} state={state.data} onClose={onClose} />
        ) : state.isError ? (
          <Problem error={state.error} />
        ) : (
          <Skeleton className="h-28" />
        )}
      </DialogContent>
    </Dialog>
  )
}

const Problem = ({ error }: { error: Error }) => (
  <p className="text-sm text-destructive">
    <ErrorMessage error={error} message={recordingMessage(error)} />
  </p>
)

/** Who can open it and when it ends, then the people. Both a new share and a live one are these fields. */
function TermsFields({
  state,
  terms,
  ends,
  disabled,
  onChange,
}: {
  state: ShareState
  terms: Terms
  /** When a live share ends, as its field shows it until another end is chosen. */
  ends?: string
  disabled: boolean
  onChange: (change: Partial<Terms>) => void
}) {
  const plan = state.public_refused === "plan"
  return (
    <>
      <div className="grid grid-cols-[minmax(0,1fr)_minmax(0,9rem)] gap-3">
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Who can open it</FieldLabel>
          <Choice
            field
            name="recording-share-audience"
            title="Who can open it"
            value={terms.audience}
            // One choice is still a menu: it names what a plan or a policy adds.
            min={1}
            disabled={disabled}
            options={[
              {
                value: "specific_emails",
                label: audiences.people.label,
                detail: state.emails_refused ? refusals.policy : audiences.people.detail,
                disabled: Boolean(state.emails_refused),
              },
              // Your own recordings belong to no team.
              ...(state.team_id.startsWith("personal:")
                ? []
                : [
                    {
                      value: "team",
                      label: audiences.team.label,
                      detail: state.emails_refused ? refusals.policy : audiences.team.detail,
                      disabled: Boolean(state.emails_refused),
                    },
                  ]),
              ...(plan
                ? []
                : [
                    {
                      value: "public",
                      label: audiences.anyone.label,
                      detail: state.public_refused ? refusals.policy : audiences.anyone.detail,
                      disabled: Boolean(state.public_refused),
                    },
                  ]),
            ]}
            onChange={(audience) => onChange({ audience: audience as Audience })}
            last={
              plan && (
                <DropdownMenuItem render={<Link href="/billing" />} className="gap-3 pr-2">
                  <ChoiceText label={audiences.anyone.label} detail={refusals.plan} />
                  <span className="shrink-0 font-medium text-foreground">Upgrade</span>
                </DropdownMenuItem>
              )
            }
          />
        </Field>
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Ends</FieldLabel>
          <Choice
            field
            name="recording-share-ends"
            title="Ends"
            label={terms.seconds === undefined ? ends : undefined}
            value={terms.seconds === undefined ? "" : String(terms.seconds)}
            disabled={disabled}
            options={shareTerms.map(({ value, label }) => ({ value: String(value), label }))}
            onChange={(seconds) => onChange({ seconds: Number(seconds) })}
          />
        </Field>
      </div>
      {terms.audience === "specific_emails" && (
        <AccessList
          entries={terms.emails}
          disabled={disabled}
          onChange={(emails) => onChange({ emails })}
          hint="Or *@company.com for everyone there."
        />
      )}
    </>
  )
}

function New({ id, state, onClose }: { id: string; state: ShareState; onClose: () => void }) {
  const queryClient = useQueryClient()
  const unlocked = useVaultUnlocked()
  const [terms, setTerms] = useState<Terms>({ audience: "specific_emails", emails: [], seconds: shareTerms[3].value })
  const create = useMutation({
    mutationFn: () => createShare(id, state, terms.audience, terms.emails, terms.seconds!),
    onSuccess: ({ share, secret }) => {
      queryClient.setQueryData(["recording-share-link", share.id], shareLink(share.id, secret))
      queryClient.setQueryData<ShareState>(shareQuery(id).queryKey, { ...state, share })
      void queryClient.invalidateQueries({ queryKey: ["recordings"] })
    },
    // Someone else shared it meanwhile: show that share.
    onError: () => queryClient.invalidateQueries({ queryKey: shareQuery(id).queryKey }),
  })
  if (state.public_refused && state.emails_refused)
    return (
      <>
        <p className="text-sm" data-recording-share-refused>
          Your{" "}
          <Link href="/access" className="underline underline-offset-4">
            policy
          </Link>{" "}
          doesn’t allow sharing recordings.
        </p>
        <DialogFooter>
          <Button variant="secondary" size="lg" onClick={onClose}>
            Close
          </Button>
        </DialogFooter>
      </>
    )
  return (
    <>
      {/* The link is made with the recording's key, so a locked vault is opened first. */}
      {!unlocked && <EnvUnlock title="Recordings are encrypted. Enter your environment password to share this one." />}
      <TermsFields
        state={state}
        terms={terms}
        disabled={create.isPending}
        onChange={(change) => setTerms({ ...terms, ...change })}
      />
      {create.isError && <Problem error={create.error} />}
      <DialogFooter>
        <Button variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
          Cancel
        </Button>
        <Button
          size="lg"
          disabled={
            !unlocked || create.isPending || (terms.audience === "specific_emails" && terms.emails.length === 0)
          }
          onClick={() => create.mutate()}
        >
          {create.isPending ? "Creating…" : "Create link"}
        </Button>
      </DialogFooter>
    </>
  )
}

function Live({
  id,
  state,
  share,
  onClose,
}: {
  id: string
  state: ShareState
  share: RecordingShare
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const unlocked = useVaultUnlocked()
  const { relative } = useTimeFormat(60_000)
  // Chosen, but nobody listed yet: it changes with the first person.
  const [inviting, setInviting] = useState(false)
  const stored = (next: RecordingShare | null) => {
    queryClient.setQueryData<ShareState>(shareQuery(id).queryKey, { ...state, share: next })
    void queryClient.invalidateQueries({ queryKey: ["recordings"] })
  }
  const link = useQuery({
    queryKey: ["recording-share-link", share.id],
    queryFn: () => openShareLink(id, state, share),
    enabled: unlocked,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  const save = useMutation({
    mutationFn: (change: Schemas["RecordingShareUpdate"]) => updateShare(id, change),
    onSuccess: (next) => {
      setInviting(false)
      stored(next)
    },
    onError: () => queryClient.invalidateQueries({ queryKey: shareQuery(id).queryKey }),
  })
  const stop = useMutation({
    mutationFn: () => stopShare(id),
    onSuccess: () => {
      stored(null)
      onClose()
    },
  })
  const terms: Terms = {
    audience: inviting ? "specific_emails" : share.audience,
    emails: inviting ? [] : share.allowed_emails,
  }
  const change = ({ audience, emails, seconds }: Partial<Terms>) => {
    if (seconds !== undefined) save.mutate({ ttl_seconds: seconds })
    else if (audience === "specific_emails") setInviting(share.audience !== "specific_emails")
    else if (audience) save.mutate({ audience })
    // Nobody left would be nobody at all, which is what Stop sharing does.
    else if (emails?.length) save.mutate({ audience: "specific_emails", allowed_emails: emails })
    else if (emails) stop.mutate()
  }
  const busy = save.isPending || stop.isPending
  return (
    <>
      {!unlocked ? (
        <EnvUnlock title="The link is encrypted. Enter your environment password to copy it." />
      ) : link.isError ? (
        <Problem error={link.error} />
      ) : !link.data ? (
        <Skeleton className="h-8" />
      ) : (
        <CopyRow value={link.data} className="font-mono text-code">
          {/* All of it: its last part is the key. */}
          <span className="block wrap-anywhere whitespace-normal">{link.data}</span>
        </CopyRow>
      )}
      <TermsFields
        state={state}
        terms={terms}
        ends={share.expires_at ? relative(share.expires_at).replace(/^i/, "I") : "Never"}
        disabled={busy}
        onChange={change}
      />
      {inviting && (
        <p className="-mt-2 text-xs text-muted-foreground">
          {share.audience === "team" ? "Your team" : "Anyone with the link"} can open it until you add someone.
        </p>
      )}
      {(save.isError || stop.isError) && <Problem error={(save.error ?? stop.error)!} />}
      <DialogFooter>
        <Button
          variant="ghost"
          size="lg"
          className="text-destructive sm:mr-auto sm:-ml-2.5"
          disabled={busy}
          onClick={() => stop.mutate()}
        >
          {stop.isPending ? "Stopping…" : "Stop sharing"}
        </Button>
        <Button variant="secondary" size="lg" onClick={onClose}>
          Done
        </Button>
      </DialogFooter>
    </>
  )
}
