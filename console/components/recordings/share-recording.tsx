"use client"

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useApiQuery, type Schemas } from "@/lib/api"
import { recordingMessage } from "@/lib/recordings"
import {
  createShare,
  openShareLink,
  shareLink,
  shareQuery,
  shareTerms,
  stopShare,
  updateShare,
  type RecordingShare,
  type ShareState,
} from "@/lib/recording-share"
import { useTimeFormat } from "@/lib/use-time-format"
import { AccessList, type AccessChange } from "@/components/access-list"
import { Choice } from "@/components/choice"
import { CopyRow } from "@/components/copy-button"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { ErrorMessage } from "@/components/error-reference"
import { useVaultUnlocked } from "@/components/recordings/recording-names"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { AudienceChoice } from "@/components/tunnels/free-browser-gate"
import { Skeleton } from "@/components/ui/skeleton"

type Audience = RecordingShare["audience"]
/** The server's audiences in the words every "Who can open it" menu uses. */
const audienceNames = { public: "anyone", specific_emails: "people", team: "team" } as const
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
          <DialogTitle>Share {title}</DialogTitle>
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
  listDisabled = disabled,
  onChange,
  onPeople,
}: {
  state: ShareState
  terms: Terms
  /** When a live share ends, as its field shows it until another end is chosen. */
  ends?: string
  disabled: boolean
  /** Adding and removing people queue behind each other, so they stay open while one saves. */
  listDisabled?: boolean
  onChange: (change: Partial<Terms>) => void
  onPeople: (change: AccessChange) => void | Promise<unknown>
}) {
  return (
    <>
      <div className="grid grid-cols-[minmax(0,1fr)_minmax(0,9rem)] gap-3">
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Who can open it</FieldLabel>
          <AudienceChoice
            field
            name="recording-share"
            value={audienceNames[terms.audience]}
            gated={state.public_refused === "plan"}
            closed={state.public_refused === "policy"}
            upgradeDetail="On paid plans."
            me={false}
            team={!state.team_id.startsWith("personal:")}
            disabled={disabled}
            onChange={(next) =>
              onChange({ audience: next === "anyone" ? "public" : next === "team" ? "team" : "specific_emails" })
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
          disabled={listDisabled}
          onChange={onPeople}
          describe={recordingMessage}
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
        onPeople={(change) => setTerms({ ...terms, emails: change(terms.emails) })}
      />
      {create.isError && <Problem error={create.error} />}
      <DialogFooter>
        <Button variant="outline" size="lg" onClick={onClose} disabled={create.isPending}>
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
  // Every change to this share waits for the one before it.
  const scope = { id: `recording-share:${share.id}` }
  const save = useMutation({
    scope,
    mutationFn: (change: Schemas["RecordingShareUpdate"]) => updateShare(id, change),
    onSuccess: (next) => {
      setInviting(false)
      stored(next)
    },
    onError: () => queryClient.invalidateQueries({ queryKey: shareQuery(id).queryKey }),
  })
  const people = useMutation({
    scope,
    mutationFn: async (change: AccessChange) => {
      const now = queryClient.getQueryData<ShareState>(shareQuery(id).queryKey)?.share
      if (!now) return
      const emails = change(now.audience === "specific_emails" ? now.allowed_emails : [])
      // Nobody left would be nobody at all, which is what Stop sharing does.
      if (!emails.length) {
        await stopShare(id)
        stored(null)
        return onClose()
      }
      stored(await updateShare(id, { audience: "specific_emails", allowed_emails: emails }))
      setInviting(false)
    },
    onError: () => queryClient.invalidateQueries({ queryKey: shareQuery(id).queryKey }),
  })
  const stop = useMutation({
    scope,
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
  const change = ({ audience, seconds }: Partial<Terms>) => {
    if (seconds !== undefined) save.mutate({ ttl_seconds: seconds })
    else if (audience === "specific_emails") setInviting(share.audience !== "specific_emails")
    else if (audience === share.audience) setInviting(false)
    else if (audience) save.mutate({ audience })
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
        <CopyRow value={link.data} className="font-mono text-code" />
      )}
      <TermsFields
        state={state}
        terms={terms}
        ends={share.expires_at ? relative(share.expires_at).replace(/^i/, "I") : "Never"}
        disabled={busy || people.isPending}
        listDisabled={busy}
        onChange={change}
        onPeople={(next) => people.mutateAsync(next)}
      />
      {inviting && (
        <p className="-mt-2 text-xs text-muted-foreground">
          {share.audience === "team" ? "Your team" : "Anyone with the link"} can open it until you add someone.
        </p>
      )}
      {(save.isError || stop.isError) && <Problem error={(save.error ?? stop.error)!} />}
      <DialogFooter>
        <DangerButton className="sm:mr-auto sm:-ml-2.5" disabled={busy} onClick={() => stop.mutate()}>
          {stop.isPending ? "Stopping…" : "Stop sharing"}
        </DangerButton>
        <Button variant="secondary" size="lg" onClick={onClose}>
          Done
        </Button>
      </DialogFooter>
    </>
  )
}
