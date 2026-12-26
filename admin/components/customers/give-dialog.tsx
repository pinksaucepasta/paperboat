"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { ChoiceField, futureTime, TextField, UntilField } from "@/components/fields"
import { operatorAction, type Schemas } from "@/lib/api"
import { limitNames, type Scope } from "@/lib/customers"
import { useAllPages } from "@/lib/paging"
import { useNow } from "@/lib/use-now"

type Product = Schemas["AdminBillingProduct"]
type Entitlements = Schemas["OperatorEntitlements"]

const whole = (text: string, least: number, most: number) =>
  /^\d{1,9}$/.test(text) && Number(text) >= least && Number(text) <= most

/**
 * Give a customer a plan for some days, or one allowance beyond their plan: traffic, a higher limit, an add-on, or full
 * speed after the traffic is used up. Each ends by itself at its date, or when it is taken back.
 */
export function GiveDialog({
  scope,
  id,
  name,
  revision,
  entitlements,
  close,
}: {
  scope: Scope
  id: string
  name: string
  /** The plan's revision; 1 before there is one. */ revision: number
  entitlements?: Entitlements
  close: () => void
}) {
  const workspace = `${scope}:${id}`
  const path = `/v1/admin/billing/workspaces/${encodeURIComponent(workspace)}`
  const team = scope === "team"
  const throttled = entitlements?.bandwidth.throttled ?? false
  const [what, setWhat] = useState("plan")
  const [product, setProduct] = useState("")
  const [days, setDays] = useState("30")
  const [seats, setSeats] = useState("5")
  const [amount, setAmount] = useState("")
  const [until, setUntil] = useState("")
  const now = useNow()
  const products = useAllPages<Product>("/v1/admin/billing/products", "products")
  const plans = (products.data ?? []).filter((p) => p.active && p.catalog_type === `${scope}_subscription`)
  const plan = product || (plans[0]?.code ?? "")
  const ends = futureTime(until, now)
  const limit = entitlements?.limits.find((l) => l.kind === what)
  const counted = what in limitNames
  const amountOk =
    what === "bandwidth"
      ? /^\d{1,7}(\.\d{1,3})?$/.test(amount) && Number(amount) > 0
      : !counted || whole(amount, 1, 999_999_999)
  const valid =
    what === "plan"
      ? plan !== "" && whole(days, 1, 366) && (!team || whole(seats, 1, 128))
      : amountOk && ends !== undefined
  return (
    <ActionDialog
      open
      onOpenChange={close}
      title={`Give ${name} a plan or allowance`}
      target={workspace}
      reason
      submitLabel="Give"
      pendingLabel="Giving…"
      valid={valid}
      run={(h) =>
        what === "plan"
          ? operatorAction("POST", `${path}/grant`, h, {
              revision,
              product_code: plan,
              days: Number(days),
              ...(team && { quantity: Number(seats) }),
            })
          : operatorAction("POST", `${path}/entitlements`, h, {
              entitlement: what,
              amount: what === "bandwidth" ? Math.round(Number(amount) * 1e9) : counted ? Number(amount) : 1,
              ...(ends && { ends_at: ends }),
            })
      }
    >
      <ChoiceField
        label="What"
        value={what}
        onChange={(next) => {
          setWhat(next)
          setAmount("")
        }}
        options={[
          { value: "plan", label: "A plan for some days" },
          { value: "bandwidth", label: "Extra traffic" },
          ...(throttled ? [{ value: "throttle_lift", label: "Full speed, though the traffic is used up" }] : []),
          ...Object.entries(limitNames)
            .filter(([kind]) => team || kind !== "seats")
            .map(([value, label]) => ({ value, label: `Another limit: ${label}` })),
          ...(team
            ? [
                { value: "sso", label: "SSO" },
                { value: "scim", label: "SCIM" },
              ]
            : []),
        ]}
      />
      {what === "plan" ? (
        <>
          <ChoiceField
            label="Plan"
            value={plan}
            onChange={setProduct}
            options={plans.map((p) => ({ value: p.code, label: p.display_name }))}
            wrong={products.isError || (products.isSuccess && plans.length === 0)}
            hint={
              products.isError
                ? "Couldn’t load the plans."
                : products.isSuccess && plans.length === 0
                  ? "No plan is on sale."
                  : "Refused while they pay for a plan."
            }
          />
          <div className="grid gap-4 sm:grid-cols-2">
            <TextField label="Days" value={days} onChange={setDays} inputMode="numeric" hint="1 to 366" />
            {team && <TextField label="Seats" value={seats} onChange={setSeats} inputMode="numeric" hint="1 to 128" />}
          </div>
        </>
      ) : (
        <>
          {what === "bandwidth" && (
            <TextField
              label="Amount in GB"
              value={amount}
              onChange={setAmount}
              inputMode="decimal"
              hint="Added to what they have."
            />
          )}
          {counted && (
            <TextField
              label="New limit"
              value={amount}
              onChange={setAmount}
              inputMode="numeric"
              hint={
                limit
                  ? `Now ${limit.limit ?? "no limit"}. The new one replaces it, higher or lower.`
                  : "Replaces their plan’s value, higher or lower."
              }
            />
          )}
          <UntilField value={until} onChange={setUntil} now={now} forever="Empty keeps it until you take it back." />
        </>
      )}
    </ActionDialog>
  )
}
