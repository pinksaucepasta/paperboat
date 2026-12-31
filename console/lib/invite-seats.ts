import type { QueryClient } from "@tanstack/react-query"
import { api, ApiError, idempotencyKey, type Workspace } from "@/lib/api"
import {
  billingKey,
  billingQuery,
  planEnded,
  seatPreviewKey,
  setSeats,
  type BillingWorkspace,
  type ChangePreview,
} from "@/lib/billing"
import {
  invitationCheckQuery,
  inviteMember,
  teamInvitationsQuery,
  teamQuery,
  type TeamRole,
  type TeamSummary,
} from "@/lib/teams"

/** Seats the team can fill, as the server counts them for an invitation (teams/seat_capacity.go). */
const capacity = (billing: BillingWorkspace) =>
  billing.seats_granted ?? Math.min(billing.seats_bought, billing.scheduled_seats ?? billing.seats_bought)

/** Seats nobody holds. Fewer addresses than that never need the server's count. */
export const freeSeats = (billing: BillingWorkspace) => Math.max(0, capacity(billing) - billing.seats_used)

export type SeatNeed = {
  /** Invitations that take a seat, as the server counts them. */
  invitations: number
  /** Seats missing for them, 0 when they fit. */
  missing: number
  /** The seat count to buy. */
  quantity: number
  /** What to do about missing seats: buy here, ask who may, or what Billing says about a team that cannot buy. */
  way: "buy" | "ask" | "granted" | "fixed" | "plan"
}

export function seatNeed(billing: BillingWorkspace, count: number, now: number): SeatNeed {
  return {
    invitations: count,
    missing: count && Math.max(0, billing.seats_used + count - capacity(billing)),
    quantity: billing.seats_used + count,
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

/** What came of one attempt: each address, the seats bought for them, and the error that stopped it before any invitation. */
export type InviteResult = { outcomes: Outcome[]; seats: number; error?: Error }

export type Outcome = { email: string; url?: string; error?: ApiError | Error }

/** One attempt to buy a seat count: a retry sends the same key until the payment is known to have failed. */
export type SeatPurchase = { quantity: number; key: string }

/** Buys the seats shown, after the server said that each address can be invited. Returns how many are new; it throws when nobody may be invited yet. */
async function buySeats(
  queryClient: QueryClient,
  workspace: Workspace,
  emails: string[],
  role: TeamRole,
  shown: { quantity: number; preview: ChangePreview },
  purchase: { current?: SeatPurchase },
) {
  const [billing, checks] = await Promise.all([
    queryClient.fetchQuery({ ...billingQuery(workspace), staleTime: 0 }),
    queryClient.fetchQuery(invitationCheckQuery(workspace.id, emails, role)),
  ])
  const need = seatNeed(billing, checks.filter(({ seat }) => seat).length, Date.now())
  if (!need.missing) return 0
  if (checks.some(({ refused }) => refused))
    throw new ApiError(409, "invitation_refused", "Some addresses cannot be invited. Remove them first.")
  if (need.way !== "buy" || need.quantity !== shown.quantity)
    throw new ApiError(409, "seats_changed", "The team’s seats just changed. Check the new price, then try again.")
  if (purchase.current?.quantity !== need.quantity)
    purchase.current = { quantity: need.quantity, key: idempotencyKey() }
  try {
    await setSeats(workspace, need.quantity, shown.preview, purchase.current.key)
  } catch (error) {
    if (error instanceof ApiError && ["payment_required", "billing_operation_failed"].includes(error.code))
      purchase.current = undefined
    throw error
  }
  purchase.current = undefined
  // A planned cut that is only made smaller buys nothing.
  return Math.max(0, need.quantity - billing.seats_bought)
}

/**
 * Buys the missing seats, if `buy` says so, then invites. Each invitation changes the team's generation, so they are sent one after
 * another, each against the team as it now is. Seats stay when an invitation fails; its address is in the outcomes.
 */
export async function inviteAll(
  queryClient: QueryClient,
  workspace: Workspace,
  emails: string[],
  role: TeamRole,
  buy: { quantity: number; preview: ChangePreview } | undefined,
  purchase: { current?: SeatPurchase },
): Promise<InviteResult> {
  let seats = 0
  if (buy)
    try {
      seats = await buySeats(queryClient, workspace, emails, role, buy, purchase)
    } catch (error) {
      // The next try is about the price and the seats as they are now.
      await Promise.all(
        [billingKey(workspace.id), seatPreviewKey(workspace)].map((queryKey) =>
          queryClient.invalidateQueries({ queryKey }),
        ),
      )
      throw error
    }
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
  return { outcomes: results, seats }
}
