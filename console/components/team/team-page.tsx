"use client"

import { useCount } from "@/lib/last-count"
import { ListOrEmpty } from "@/components/list-or-empty"
import { slug } from "@/lib/format"
import { EnvelopeSimpleIcon, MinusIcon, PlusIcon, UsersThreeIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useRouter, useSearchParams } from "next/navigation"
import { useEffect, useMemo, useState, useSyncExternalStore } from "react"
import { useFeature } from "@/lib/features"
import { idempotencyKey, meQuery, needsSso, useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { billingLive, billingProductsQuery, notLiveTitle, yearlySaving } from "@/lib/billing"
import {
  answerInvitation,
  createPaidTeam,
  createTeam,
  myInvitationsQuery,
  roleLabels,
  teamIdProblem,
} from "@/lib/teams"
import { setWorkspace, useWorkspaceId } from "@/lib/workspace"
import { TeamManage, TeamSkeleton, teamTabOf } from "@/components/team/team-members"
import { Time } from "@/components/time"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { confirmFor, PaymentConfirming, PaymentLate } from "@/components/billing/payment-pending"
import { PurchaseTerms, usePurchaseTerms } from "@/components/billing/purchase-terms"
import { YearlyLabel } from "@/components/billing/yearly-label"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { SectionHeading } from "@/components/section"
import { ErrorMessage } from "@/components/error-reference"
import { ListToolbar } from "@/components/list-toolbar"
import { useShellState } from "@/lib/use-shell-state"
import { cleanInput } from "@/lib/lowercase"
import { TextSkeleton } from "@/components/skeletons"

export function TeamPage() {
  const workspace = useWorkspace()
  // `?team=<id>` (the WorkOS Admin Portal returns to /team?team=<id>&tab=security) opens that
  // team when it is one of yours; the server still checks every request.
  const params = useSearchParams()
  const chosen = useWorkspaceId()
  const wanted = params.get("team")
  const create = params.get("create") === "1"
  const workspaces = useApiQuery(workspacesQuery).data
  useEffect(() => {
    // Picking another workspace here takes it out of the address first: the pick wins.
    if (new URLSearchParams(window.location.search).get("team") !== wanted) return
    if (wanted && wanted !== workspace?.id && workspaces?.some((item) => item.kind === "team" && item.id === wanted))
      setWorkspace(wanted)
  }, [wanted, workspace?.id, workspaces])
  // Before the workspace is known the cookie says which of the two pages it is; the prerendered shell draws the Teams
  // view, whose buttons and headings are fixed: only its rows are placeholders.
  if (!workspace && chosen !== "personal") return <TeamSkeleton id={chosen} tab={teamTabOf(params.get("tab"))} />
  if (!workspace) return <Teams createRequested={create} />
  return workspace.kind === "team" ? <TeamManage workspace={workspace} /> : <Teams createRequested={create} />
}

/**
 * Back from Checkout (`?created=<team>`): the team exists once the payment webhook lands, a moment
 * after the redirect. Refreshes the workspace list until it shows up, then opens the team.
 * Returns the team being confirmed (`late` once the page stopped asking by itself), or undefined.
 */
function useConfirmedTeam(workspaceIds: string[] | undefined) {
  const queryClient = useQueryClient()
  const created = useSyncExternalStore(
    () => () => {},
    () => new URLSearchParams(window.location.search).get("created"),
    () => null,
  )
  const [late, setLate] = useState(false)
  const arrived = Boolean(created && workspaceIds?.includes(created))
  useEffect(() => {
    if (!created) return
    if (arrived) {
      window.history.replaceState(null, "", "/team")
      setWorkspace(created)
      return
    }
    const timer = setInterval(() => queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey }), 2000)
    // Stop asking after a while and say so; the team still appears in the list once it exists.
    const stop = setTimeout(() => {
      clearInterval(timer)
      setLate(true)
    }, confirmFor)
    return () => {
      clearInterval(timer)
      clearTimeout(stop)
    }
  }, [created, arrived, queryClient])
  const refresh = () => void queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
  return created && !arrived ? { team: created, late, refresh } : undefined
}

/** In Personal: the teams you belong to, invitations waiting for you, and creating a team. */
export function Teams({
  createRequested = false,
}: {
  /** `?create=1` (from the Teams prompt elsewhere) opens Create team once. */ createRequested?: boolean
}) {
  const workspaces = useApiQuery(workspacesQuery)
  const confirming = useConfirmedTeam(workspaces.data?.map((workspace) => workspace.id))
  const invitations = useApiQuery(myInvitationsQuery)
  const router = useRouter()
  const [creating, setCreating] = useShellState("team/team-page.tsx:creating", false)
  // Handled once per arrival: closing the dialog must not reopen it before the URL is cleaned.
  const [handledCreate, setHandledCreate] = useState(false)
  if (createRequested && !handledCreate) {
    setHandledCreate(true)
    setCreating(true)
  }
  if (!createRequested && handledCreate) setHandledCreate(false)
  useEffect(() => {
    if (createRequested) router.replace("/team", { scroll: false })
  }, [createRequested, router])
  const teams = workspaces.data?.filter((workspace) => workspace.kind === "team") ?? []
  const none = workspaces.isError ? false : workspaces.data && teams.length === 0
  const [search, setSearch] = useShellState("team/team-page.tsx:search", "")
  const rows = useCount("teams", workspaces.data && teams.length, 3)
  const found = teams.filter((team) => team.name.toLowerCase().includes(search.trim().toLowerCase()))
  const me = useApiQuery(meQuery).data
  const sells = useFeature("billing")
  // The list also holds invitations you sent; only those addressed to you belong here.
  const pending =
    invitations.data?.filter(
      (invitation) =>
        invitation.state === "pending" &&
        me &&
        invitation.created_by !== me.id &&
        (invitation.account_id === me.id || invitation.email?.toLowerCase() === me.email.toLowerCase()),
    ) ?? []

  return (
    <div className="flex flex-col gap-10">
      {/* With no team yet, the card below is the one place that offers it. */}
      <ListOrEmpty isEmpty={none} empty={null}>
        <header className="flex items-center justify-end gap-2">
          <Button size="lg" onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            Create team
          </Button>
        </header>
      </ListOrEmpty>

      {pending.length > 0 && (
        <section className="flex flex-col gap-3">
          <SectionHeading title="Invitations" />
          {pending.map((invitation) => (
            <InvitationCard
              key={invitation.invitation_id}
              id={invitation.invitation_id}
              team={invitation.team_id}
              role={invitation.role}
              expires={invitation.expires_at}
            />
          ))}
        </section>
      )}

      {confirming &&
        (confirming.late ? (
          <PaymentLate team={confirming.team} onRefresh={confirming.refresh} />
        ) : (
          <div className="text-sm">
            <PaymentConfirming team={confirming.team} />
          </div>
        ))}

      <section className="flex flex-col gap-3">
        <SectionHeading title="Your teams" />
        <ListOrEmpty
          isEmpty={none}
          empty={
            <div className="flex flex-col items-center gap-3 surface rounded-lg px-6 py-12 text-center">
              <UsersThreeIcon className="size-8 text-muted-foreground" />
              <p className="font-medium">Work on machines together</p>
              <p className="max-w-sm text-sm text-muted-foreground">
                Share machines, ENV and config with your team{sells && ", with roles and seats billed together"}.
              </p>
              <Button size="lg" onClick={() => setCreating(true)}>
                <PlusIcon data-icon="inline-start" />
                Create team
              </Button>
            </div>
          }
        >
          <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search teams" }} />
          {/* An account can be in a hundred teams: the list scrolls, the page stays. */}
          <div className="flex max-h-96 flex-col divide-y divide-divider overflow-y-auto border-y border-divider">
            {workspaces.isPending && <LoadingTeams rows={rows} />}
            {workspaces.data && found.length === 0 && (
              <p className="py-8 text-center text-sm text-muted-foreground">No teams match</p>
            )}
            {found.map((team) => (
              <button
                key={team.id}
                type="button"
                onClick={() => setWorkspace(team.id)}
                className="flex h-16 shrink-0 items-center gap-3 px-3 text-left text-sm hover:bg-surface"
              >
                <Avatar className="size-9 rounded-md">
                  <AvatarFallback className="rounded-md bg-primary/12 font-semibold text-primary dark:text-foreground">
                    {team.name.slice(0, 1).toUpperCase()}
                  </AvatarFallback>
                </Avatar>
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate font-medium">{team.name}</span>
                  <span className="truncate text-xs text-muted-foreground">
                    {needsSso(team)
                      ? "Needs company sign-in"
                      : `${roleLabels[team.role]}${team.name !== team.id ? ` · ${team.id}` : ""}`}
                  </span>
                </span>
                <span className="text-muted-foreground">Open</span>
              </button>
            ))}
          </div>
        </ListOrEmpty>
      </section>

      <CreateTeamDialog open={creating} onOpenChange={setCreating} />
    </div>
  )
}

function InvitationCard({ id, team, role, expires }: { id: string; team: string; role: string; expires: string }) {
  const queryClient = useQueryClient()
  const answer = useMutation({
    mutationFn: (reply: "accept" | "decline") => answerInvitation(id, reply),
    onSuccess: async (_, reply) => {
      await queryClient.invalidateQueries({ queryKey: myInvitationsQuery.queryKey })
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
      if (reply === "accept") setWorkspace(team)
    },
  })
  return (
    <div className="flex flex-wrap items-center gap-4 surface rounded-lg p-4">
      <EnvelopeSimpleIcon className="size-5 text-primary" />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5 text-sm">
        <span>
          You&apos;re invited to join <span className="font-medium">{team}</span> as{" "}
          {roleLabels[role]?.toLowerCase() ?? role}
        </span>
        <span className="text-muted-foreground">
          Expires <Time iso={expires} relative />
        </span>
        {answer.isError && (
          <span className="text-destructive">
            <ErrorMessage error={answer.error} />
          </span>
        )}
      </div>
      <Button variant="outline" size="lg" disabled={answer.isPending} onClick={() => answer.mutate("decline")}>
        Decline
      </Button>
      <Button variant="outline" size="lg" disabled={answer.isPending} onClick={() => answer.mutate("accept")}>
        Join team
      </Button>
    </div>
  )
}

function CreateTeamDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Create team</DialogTitle>
        </DialogHeader>
        {open && <NewTeam onCancel={() => onOpenChange(false)} />}
      </DialogContent>
    </Dialog>
  )
}

/** The form, or who to ask on a self-hosted server that keeps making teams to its admins. */
export function NewTeam({ onCancel }: { onCancel: () => void }) {
  if (useApiQuery(meQuery).data?.may_create_team === false)
    return <p className="text-sm">Only an admin of this server can make a team. Ask them to make one for you.</p>
  return <CreateTeamForm onCancel={onCancel} />
}

const typedId = (text: string) => text.toLowerCase().replace(/[^a-z0-9-]/g, "-")

/** Creating a team is paying first; on a server that sells no plans it takes just its name and ID. */
function CreateTeamForm({ onCancel }: { onCancel: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useShellState("team/team-page.tsx:name", "")
  const [ownId, setOwnId] = useShellState<string | null>("team/team-page.tsx:id", null)
  // The ID follows the name until somebody writes their own.
  const id = ownId ?? slug(name).slice(0, 63).replace(/-+$/, "")
  const [seats, setSeats] = useShellState("team/team-page.tsx:seats", 1)
  const [period, setPeriod] = useShellState<"month" | "year">("team/team-page.tsx:period", "month")
  const terms = usePurchaseTerms()
  const sells = useFeature("billing")
  const paid = sells && billingLive.paidTeamCreate
  const workspace = useWorkspace()
  const products = useApiQuery({ ...billingProductsQuery(workspace), enabled: paid && Boolean(workspace) })
  // One operation per distinct order: changing the team, seats or interval is a new order.
  const key = useMemo(() => idempotencyKey(), [id, name, seats, period, terms]) // eslint-disable-line react-hooks/exhaustive-deps
  const problem = id ? teamIdProblem(id) : undefined
  const valid = id !== "" && !problem && name.trim() !== ""
  const create = useMutation({
    mutationFn: async () => {
      if (paid) return window.location.assign(await createPaidTeam(id, name.trim(), seats, period, key, terms!))
      const team = await createTeam(id, name.trim())
      await queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
      setWorkspace(team.team_id)
    },
  })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (valid && (!paid || terms)) create.mutate()
      }}
    >
      <Field className="gap-1.5">
        <FieldLabel htmlFor="team-name">Name</FieldLabel>
        <Input
          id="team-name"
          autoFocus
          placeholder="Acme Inc"
          maxLength={63}
          value={name}
          onChange={(event) => setName(event.target.value)}
          autoComplete="off"
        />
      </Field>
      <Field className="gap-1.5" data-invalid={problem ? true : undefined}>
        <FieldLabel htmlFor="team-id">Team ID</FieldLabel>
        <Input
          id="team-id"
          placeholder="acme-inc"
          value={id}
          onChange={(event) => setOwnId(cleanInput(event.target, typedId))}
          aria-invalid={Boolean(problem)}
          autoCapitalize="none"
          autoComplete="off"
          spellCheck={false}
        />
        {problem ? (
          <FieldError>{problem}</FieldError>
        ) : (
          <span className="text-xs text-muted-foreground">
            Used in commands and links. No other team has the same ID, and it can&apos;t change later.
          </span>
        )}
      </Field>
      {sells && (
        <Field className="gap-1.5" title={paid ? undefined : notLiveTitle}>
          <FieldLabel>Seats</FieldLabel>
          <span className="flex items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="icon-lg"
              aria-label="Fewer seats"
              disabled={!paid || seats <= 1}
              onClick={() => setSeats(seats - 1)}
            >
              <MinusIcon />
            </Button>
            <span className="w-6 text-center tabular-nums">{seats}</span>
            <Button
              type="button"
              variant="outline"
              size="icon-lg"
              aria-label="More seats"
              disabled={!paid}
              onClick={() => setSeats(seats + 1)}
            >
              <PlusIcon />
            </Button>
          </span>
          <ToggleGroup
            value={[period]}
            onValueChange={(next) => next[0] && setPeriod(next[0] as "month" | "year")}
            variant="segmented"
            disabled={!paid}
          >
            <ToggleGroupItem value="month">Monthly</ToggleGroupItem>
            <ToggleGroupItem value="year">
              <YearlyLabel off={yearlySaving(products.data, "team_subscription")} />
            </ToggleGroupItem>
          </ToggleGroup>
          <span className="text-xs text-muted-foreground">
            {paid
              ? "You take one seat. Add more any time; new seats are charged for the rest of the period."
              : `${notLiveTitle}: teams are created free for now.`}
          </span>
        </Field>
      )}
      {paid && <PurchaseTerms>Renews until you cancel.</PurchaseTerms>}
      {create.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={create.error} />
        </p>
      )}
      <DialogFooter>
        <Button type="button" size="lg" variant="outline" disabled={create.isPending} onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" size="lg" disabled={!valid || (paid && !terms) || create.isPending}>
          {create.isPending ? "Creating…" : paid ? "Continue to payment" : "Create team"}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** Team rows while they load: avatar tile, name and role lines, and "Open". */
function LoadingTeams({ rows }: { rows: number }) {
  return Array.from({ length: rows }, (_, index) => (
    <div key={index} className="flex h-16 shrink-0 items-center gap-3 px-3 text-sm">
      <Skeleton className="size-9 rounded-md" />
      <span className="flex min-w-0 flex-1 flex-col">
        <TextSkeleton className="w-32" />
        <TextSkeleton line="text-xs" className="w-24" />
      </span>
      <span className="text-muted-foreground">Open</span>
    </div>
  ))
}
