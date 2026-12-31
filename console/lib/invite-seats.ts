import type { QueryClient } from "@tanstack/react-query"
import { api, ApiError, idempotencyKey, type Workspace } from "@/lib/api"
import { billingKey, billingQuery, planEnded, seatPreviewKey, setSeats, type BillingWorkspace } from "@/lib/billing"
import {
  inviteMember,
  teamInvitationsQuery,
  teamQuery,
  type Team,
  type TeamInvitation,
  type TeamRole,
  type TeamSummary,
} from "@/lib/teams"

/** Seats the team can fill, as the server counts them for an invitation (teams/seat_capacity.go). */
const capacity = (billing: BillingWorkspace) =>
  billing.seats_granted ?? Math.min(billing.seats_bought, billing.scheduled_seats ?? billing.seats_bought)

export type SeatNeed = {
  free: number
  /** Invitations that take a seat: not to members, nor to people with an open invitation. */
  invitations: number
  /** Seats missing for them, 0 when they fit. */
  missing: number
  /** The seat count to buy, and the one it replaces. */
  quantity: number
  bought: number
  /** What to do about missing seats: buy here, ask who may, or what Billing says about a team that cannot buy. */
  way: "buy" | "ask" | "granted" | "fixed" | "plan"
}

export function seatNeed(
  billing: BillingWorkspace,
  team: Team,
  invitations: TeamInvitation[],
  emails: string[],
  now: number,
): SeatNeed {
  const seated = new Set(
    [
      ...team.members.filter((member) => member.active),
      ...invitations.filter((invitation) => invitation.state === "pending"),
    ].map(({ email }) => email?.toLowerCase()),
  )
  const count = emails.filter((email) => !seated.has(email)).length
  const free = Math.max(0, capacity(billing) - billing.seats_used)
  return {
    free,
    invitations: count,
    missing: count && Math.max(0, billing.seats_used + count - capacity(billing)),
    quantity: billing.seats_used + count,
    bought: billing.seats_bought,
    way: !billing.can_manage
      ? "ask"
      : billing.granted
        ? "granted"
        : !billing.product_code || planEnded(billing, now)
          ? "plan"
          : billing.seats_granted != null
            ? "fixed"
            : "buy",
  }
}

export type Outcome = { email: string; url?: string; error?: ApiError | Error }

/** One attempt to buy a seat count: a retry sends the same key until the payment is known to have failed. */
export type SeatPurchase = { quantity: number; key: string }

/** Buys the seats shown, after checking that they are still what is missing. It throws when nobody may be invited yet. */
async function buySeats(
  queryClient: QueryClient,
  workspace: Workspace,
  emails: string[],
  shown: SeatNeed,
  purchase: { current?: SeatPurchase },
) {
  const fresh = { staleTime: 0 }
  const [billing, team, invitations] = await Promise.all([
    queryClient.fetchQuery({ ...billingQuery(workspace), ...fresh }),
    queryClient.fetchQuery({ ...teamQuery(workspace.id), ...fresh }),
    queryClient.fetchQuery({ ...teamInvitationsQuery(workspace.id), ...fresh }),
  ])
  const need = seatNeed(billing, team, invitations, emails, Date.now())
  if (!need.missing) return
  if (need.way !== "buy" || need.quantity !== shown.quantity || need.bought !== shown.bought) {
    await queryClient.invalidateQueries({ queryKey: seatPreviewKey(workspace) })
    throw new ApiError(409, "seats_changed", "The team’s seats just changed. Check the new price, then try again.")
  }
  if (purchase.current?.quantity !== need.quantity)
    purchase.current = { quantity: need.quantity, key: idempotencyKey() }
  try {
    await setSeats(workspace, need.quantity, purchase.current.key)
  } catch (error) {
    if (error instanceof ApiError && ["payment_required", "billing_operation_failed"].includes(error.code))
      purchase.current = undefined
    throw error
  }
  purchase.current = undefined
}

/**
 * Buys the missing seats, if any, then invites. Each invitation changes the team's generation, so they are sent one after
 * another, each against the team as it now is. Seats stay when an invitation fails; its address is in the outcomes.
 */
export async function inviteAll(
  queryClient: QueryClient,
  workspace: Workspace,
  emails: string[],
  role: TeamRole,
  need: SeatNeed | undefined,
  purchase: { current?: SeatPurchase },
): Promise<Outcome[]> {
  if (need?.missing) await buySeats(queryClient, workspace, emails, need, purchase)
  const results: Outcome[] = []
  for (const email of emails) {
    try {
      const current = await api<TeamSummary>(`teams/${encodeURIComponent(workspace.id)}`)
      const { url } = await inviteMember(current, email, role)
      results.push({ email, url })
    } catch (error) {
      results.push({ email, error: error as Error })
    }
  }
  await Promise.all(
    [
      teamQuery(workspace.id).queryKey,
      teamInvitationsQuery(workspace.id).queryKey,
      billingKey(workspace.id),
      seatPreviewKey(workspace),
    ].map((queryKey) => queryClient.invalidateQueries({ queryKey })),
  )
  return results
}
