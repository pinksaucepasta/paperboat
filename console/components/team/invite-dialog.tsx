"use client"

import { CheckCircleIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRef, useState } from "react"
import { ApiError, clientConfigQuery, useApiQuery, type Workspace } from "@/lib/api"
import { formatPrice, notLiveTitle, seatPreviewQuery, type BillingWorkspace } from "@/lib/billing"
import { freeSeats, inviteAll, seatNeed, type Outcome, type SeatNeed, type SeatPurchase } from "@/lib/invite-seats"
import { invitationCheckQuery, memberNames, teamLive, type Team, type TeamRole } from "@/lib/teams"
import { PreviewLine } from "@/components/billing/billing-sections"
import { CopyRow } from "@/components/copy-button"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Textarea } from "@/components/ui/textarea"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { useDebounced } from "@/hooks/use-debounced"
import { useTimeFormat } from "@/lib/use-time-format"

// No "*": people type *@company.com to mean everyone there, and no mail reaches that.
const emailPattern = /^[^\s@*]+@[^\s@*]+\.[^\s@*]+$/
const maxInvites = 20

/** Emails pasted or typed, split on commas, spaces and new lines, without duplicates. */
function parseEmails(text: string) {
  return [
    ...new Set(
      text
        .split(/[\s,;]+/)
        .map((part) => part.trim().toLowerCase())
        .filter(Boolean),
    ),
  ]
}

/** The addresses typed when the window went to Billing, for when it opens again in this tab. */
const draftKey = (team: string) => `pb-invite:${team}`

type InviteTo = {
  workspace: Workspace
  team: Team
  owner: boolean
  /** Undefined where no seats are sold, and until it is read. */
  billing?: BillingWorkspace
}

/** Invite several people at once, with the seats they need. */
export function InviteDialog({
  open,
  onOpenChange,
  ...form
}: InviteTo & { open: boolean; onOpenChange: (open: boolean) => void }) {
  const [made, setMade] = useState<Outcome[]>()
  if (made)
    return (
      <InvitationLinks
        made={made}
        onDone={() => {
          setMade(undefined)
          onOpenChange(false)
        }}
      />
    )
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Invite members</DialogTitle>
        </DialogHeader>
        {open && <InviteForm {...form} onLinks={setMade} onDone={() => onOpenChange(false)} />}
      </DialogContent>
    </Dialog>
  )
}

/** The links of a server that sends no email. They are shown once, so only Done closes this. */
export function InvitationLinks({ made, onDone }: { made: Outcome[]; onDone: () => void }) {
  const links = made.filter((each) => each.url)
  const failed = made.filter((each) => each.error)
  return (
    <Dialog open>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-md" showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{links.length === 1 ? "Invitation link" : "Invitation links"}</DialogTitle>
        </DialogHeader>
        <p className="text-sm">
          {links.length === 1 ? "Mail is off. Send the link yourself." : "Mail is off. Send each link yourself."}
        </p>
        <ul className="flex min-w-0 flex-col gap-3 text-sm">
          {links.map(({ email, url }) => (
            <li key={email} className="min-w-0">
              <span className="block truncate font-medium" title={email}>
                {email}
              </span>
              <CopyRow value={url!} className="-mx-2.5 w-[calc(100%+1.25rem)] font-mono text-code" />
            </li>
          ))}
        </ul>
        {failed.length > 0 && <Outcomes outcomes={failed} />}
        <DialogFooter>
          <Button variant="secondary" size="lg" onClick={onDone}>
            Done
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Outcomes({ outcomes }: { outcomes: Outcome[] }) {
  return (
    <ul className="flex flex-col gap-1.5 text-sm">
      {outcomes.map(({ email, error }) => (
        <li key={email} className="flex items-start gap-2">
          {error ? (
            <WarningCircleIcon className="mt-0.5 size-4 shrink-0 text-destructive" />
          ) : (
            <CheckCircleIcon className="mt-0.5 size-4 shrink-0 text-success" />
          )}
          <span className="min-w-0">
            <span className="block truncate" title={email}>
              {email}
            </span>
            {error && (
              <span className="block text-muted-foreground">
                <ErrorMessage error={error} />
              </span>
            )}
          </span>
        </li>
      ))}
    </ul>
  )
}

/** What stands between the invitations and their seats, one line; what it costs when the seats are bought here. */
function SeatLine({
  need,
  billing,
  team,
  preview,
  priced,
}: {
  /** Undefined while the server counts. */
  need: SeatNeed | undefined
  billing: BillingWorkspace
  team: Team
  preview: { data?: Parameters<typeof PreviewLine>[0]["preview"]; isFetching: boolean; error: Error | null }
  /** Nothing is offered while an address cannot be invited. */
  priced: boolean
}) {
  const seats = (count: number) => `${count} ${count === 1 ? "seat" : "seats"}`
  const free = freeSeats(billing)
  if (!need) return <p className="text-sm text-muted-foreground">Calculating…</p>
  if (!need.missing)
    return (
      <p className="text-sm text-muted-foreground">
        {`${free} free ${free === 1 ? "seat" : "seats"}. Each invitation holds one until it is accepted or cancelled.`}
      </p>
    )
  const active = team.members.filter((member) => member.active)
  const teamOwner = active.find((member) => member.role === "owner")
  const says = {
    ask: `Ask ${(teamOwner && memberNames(team).get(teamOwner.account_id)) ?? "the owner"}${active.some((member) => member.role === "billing") ? " or a billing admin" : ""} to add seats.`,
    granted: `${seats(billing.seats_granted ?? billing.seats_bought)} granted. Subscribe to change seats.`,
    fixed: `${seats(billing.seats_granted ?? 0)} granted. Contact support to change them.`,
    plan: "Seats come with a Team plan. Choose one in Billing.",
  }
  return (
    <div className="flex flex-col gap-1 text-sm">
      <p>
        {`${need.invitations} ${need.invitations === 1 ? "invitation needs" : "invitations need"} ${need.missing} more ${need.missing === 1 ? "seat" : "seats"}.`}
        {need.way !== "buy" && ` ${says[need.way]}`}
      </p>
      {need.way !== "buy" || !priced ? null : preview.error ? (
        <p className="text-destructive">
          <ErrorMessage error={preview.error} />
        </p>
      ) : (
        <p className="text-muted-foreground">
          <PreviewLine preview={preview.data} pending={preview.isFetching} />
          {billing.product && ` · ${formatPrice(billing.product)} per seat each ${billing.product.interval}`}
        </p>
      )}
    </div>
  )
}

function InviteForm({
  workspace,
  team,
  owner,
  billing,
  onLinks,
  onDone,
}: InviteTo & { onLinks: (made: Outcome[]) => void; onDone: () => void }) {
  const queryClient = useQueryClient()
  const [text, setText] = useShellState(
    "team/invite-dialog.tsx:text",
    () => sessionStorage.getItem(draftKey(team.team_id)) ?? "",
  )
  const change = (next: string) => {
    sessionStorage.removeItem(draftKey(team.team_id))
    setText(next)
  }
  const [role, setRole] = useShellState<TeamRole>("team/invite-dialog.tsx:role", "member")
  const [outcomes, setOutcomes] = useState<Outcome[]>([])
  const mailOff = useQuery(clientConfigQuery).data?.features.includes("mail") === false
  const time = useTimeFormat()
  const emails = parseEmails(text)
  const invalid = emails.filter((email) => !emailPattern.test(email))
  const ready = emails.length > 0 && !invalid.length && emails.length <= maxInvites
  // Only when they might not all fit does the server say who needs a seat and who cannot be invited.
  const count = emails.length - invalid.length
  const tight = billing !== undefined && ready && count > freeSeats(billing)
  const asked = useDebounced(emails.join(","), 300)
  const check = useApiQuery({
    ...invitationCheckQuery(team.team_id, emails, role),
    enabled: tight && asked === emails.join(","),
  })
  const seated = tight
    ? check.data?.filter(({ seat }) => seat).length
    : Math.min(count, billing ? freeSeats(billing) : 0)
  const need = billing && seated !== undefined ? seatNeed(billing, seated, time.now) : undefined
  const refused: Outcome[] = tight
    ? (check.data ?? []).flatMap(({ email, refused }) =>
        refused ? [{ email, error: new ApiError(409, refused.code, refused.message) }] : [],
      )
    : []
  const buys = Boolean(need?.missing) && need?.way === "buy" && !refused.length
  const preview = useApiQuery({
    ...seatPreviewQuery(workspace, need?.quantity ?? 0),
    enabled: buys && ready,
    staleTime: 0,
  })
  const purchase = useRef<SeatPurchase>(undefined)
  // One at a time, also for a second click before the button is drawn disabled.
  const running = useRef(false)
  const send = useMutation({
    mutationFn: () =>
      inviteAll(
        queryClient,
        workspace,
        emails,
        role,
        buys ? { quantity: need!.quantity, preview: preview.data! } : undefined,
        purchase,
      ),
    onSuccess: (results) => {
      change(
        results
          .filter((result) => result.error)
          .map((result) => result.email)
          .join("\n"),
      )
      if (results.some((result) => result.url)) return onLinks(results)
      if (results.every((result) => !result.error)) return onDone()
      setOutcomes(results)
    },
    onSettled: () => {
      running.current = false
    },
  })
  const seatRequired = outcomes.some((o) => o.error instanceof ApiError && o.error.code === "seat_required")
  const toBilling =
    billing?.can_manage &&
    (need?.missing ? need.way === "granted" || need.way === "plan" || preview.isError || send.isError : seatRequired)
  const blocked =
    (tight && (!check.data || check.isFetching)) ||
    (Boolean(need?.missing) && (!buys || !preview.data || preview.isFetching || preview.isError))
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (!ready || blocked || running.current) return
        running.current = true
        send.mutate()
      }}
    >
      <Field className="gap-1.5">
        <FieldLabel htmlFor="invite-emails">Email addresses</FieldLabel>
        <Textarea
          id="invite-emails"
          autoFocus
          rows={3}
          placeholder="ana@company.com, sam@company.com"
          value={text}
          onChange={(event) => change(event.target.value)}
          spellCheck={false}
        />
        <span className={invalid.length ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
          {invalid.length
            ? `Not an email: ${invalid.join(", ")}`
            : "Separate with commas or new lines. They join after signing in with that address."}
        </span>
      </Field>
      <Field className="gap-1.5">
        <FieldLabel>Role</FieldLabel>
        <ToggleGroup
          value={[role]}
          onValueChange={(next) => next[0] && setRole(next[0] as TeamRole)}
          variant="segmented"
        >
          <ToggleGroupItem value="member">Member</ToggleGroupItem>
          <ToggleGroupItem
            value="admin"
            disabled={!owner || !teamLive.inviteRole}
            title={!teamLive.inviteRole ? `${notLiveTitle}: invite, then make them admin` : undefined}
          >
            Admin
          </ToggleGroupItem>
        </ToggleGroup>
        <span className="text-xs text-muted-foreground">
          {role === "admin"
            ? "Admins invite and remove members and manage machines."
            : "Members use the machines, ENV and config the team gives them."}
        </span>
      </Field>
      {mailOff && <p className="text-sm">Mail is off. You get a link for each person to send yourself.</p>}
      {check.isError && tight ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={check.error} />
        </p>
      ) : (
        billing && <SeatLine need={need} billing={billing} team={team} preview={preview} priced={buys} />
      )}
      {refused.length > 0 && <Outcomes outcomes={refused} />}
      {outcomes.length > 0 && !refused.length && <Outcomes outcomes={outcomes} />}
      {send.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={send.error} /> No invitation was sent.
        </p>
      )}
      <DialogFooter>
        {toBilling && (
          <Button
            variant="outline"
            size="lg"
            nativeButton={false}
            render={
              <Link
                href="/billing"
                onClick={() => {
                  sessionStorage.setItem(draftKey(team.team_id), text)
                  onDone()
                }}
              />
            }
          >
            Open Billing
          </Button>
        )}
        <Button type="submit" size="lg" disabled={!ready || blocked || send.isPending}>
          {send.isPending
            ? mailOff
              ? "Inviting…"
              : "Sending…"
            : need?.missing && buys
              ? `Add ${need.missing} ${need.missing === 1 ? "seat" : "seats"} and invite`
              : `${mailOff ? "Create" : "Send"} ${emails.length > 1 ? `${emails.length} invitations` : "invitation"}`}
        </Button>
      </DialogFooter>
    </form>
  )
}
