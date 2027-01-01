"use client"

import { KeptPart } from "@/components/kept"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { ChoiceField, optionsOf, TextField } from "@/components/fields"
import type { DialogControl } from "@/components/row-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/label"
import { operatorAction, useApiQuery, useFeature, type Data } from "@/lib/api"
import { mails } from "@/lib/customers"
import { count } from "@/lib/format"

/** The user or team to ban or let back in. `revision` is the state the page shows, so a stale page is refused. */
export type Customer = {
  kind: "accounts" | "teams"
  id: string
  name: string
  /** What is typed to ban them, when not the name. */ confirm?: string
  revision: number
}

const subscriptions = { keep: "Leave as they are", period_end: "End after the paid period", immediate: "Cancel now" }

/** The addresses they signed in from lately, each of which can be blocked with the ban. */
function Addresses({ id, chosen, onChange }: { id: string; chosen: string[]; onChange: (next: string[]) => void }) {
  const read = useApiQuery<Data<"/v1/admin/accounts/{account_id}/ips">>(
    ["account-ips", id],
    `/v1/admin/accounts/${encodeURIComponent(id)}/ips`,
  )
  const list = read.data?.ips.filter((v) => !v.own) ?? []
  if (read.isPending) return <KeptPart name="addresses" />
  if (list.length === 0) return null
  return (
    <KeptPart name="addresses">
      <fieldset className="flex flex-col gap-2 text-sm">
        <legend className="mb-2 text-xs font-medium">Also block these addresses</legend>
        {list.map((v) => (
          <Label key={v.ip} className="flex items-center gap-2">
            <Checkbox
              checked={v.blocked || chosen.includes(v.ip)}
              disabled={v.blocked}
              onCheckedChange={(on) => onChange(on === true ? [...chosen, v.ip] : chosen.filter((x) => x !== v.ip))}
            />
            <span className="font-mono text-code">{v.ip}</span>
            <span className="text-muted-foreground">
              {v.blocked ? "Already blocked" : count(v.count, "sign-in", "sign-ins")}
            </span>
          </Label>
        ))}
      </fieldset>
    </KeptPart>
  )
}

export function BanDialog({ customer: c, ...control }: { customer: Customer } & DialogControl) {
  const [plans, setPlans] = useState("keep")
  const [ips, setIPs] = useState<string[]>([])
  const [range, setRange] = useState("")
  const rangeOk = range.length <= 64 && /^[0-9a-fA-F:.]*(\/\d{1,3})?$/.test(range)
  const user = c.kind === "accounts"
  const own = useFeature("own_accounts")
  const sells = useFeature("billing")
  const blocked = [...ips, ...(range ? [range] : [])]
  return (
    <ActionDialog
      {...control}
      wide
      title={`Ban ${c.name}`}
      description={
        user
          ? "They are signed out everywhere and can’t sign in or sign up again. Their machines, tunnels and the teams they own stop. Their data is kept, and you can lift the ban."
          : "Its members lose access and its tunnels stop. Its data is kept, and you can lift the ban."
      }
      target={c.id}
      destructive
      reason="sent"
      mail={(reason) => mails.banned(user ? "your account" : c.name, reason, own)}
      confirmName={c.confirm ?? c.name}
      submitLabel="Ban"
      pendingLabel="Banning…"
      valid={rangeOk}
      run={(h) =>
        operatorAction("POST", `/v1/admin/${c.kind}/${encodeURIComponent(c.id)}/ban`, h, {
          revision: c.revision,
          ...(sells && { subscriptions: plans }),
          ...(blocked.length > 0 && { block_ips: blocked }),
        })
      }
    >
      {sells && <ChoiceField label="Paid plans" value={plans} onChange={setPlans} options={optionsOf(subscriptions)} />}
      {user && (
        <>
          <Addresses id={c.id} chosen={ips} onChange={setIPs} />
          <TextField
            label="Also block a range"
            optional
            value={range}
            onChange={setRange}
            placeholder="203.0.113.0/24"
            wrong={!rangeOk}
            hint={rangeOk ? undefined : "An address or a range such as 203.0.113.0/24."}
          />
        </>
      )}
    </ActionDialog>
  )
}

export function UnbanDialog({ customer: c, ...control }: { customer: Customer } & DialogControl) {
  const sells = useFeature("billing")
  return (
    <ActionDialog
      {...control}
      title={`Lift the ban of ${c.name}?`}
      description={`${c.kind === "accounts" ? "They can sign in again, and the teams stopped with them come back." : "It works again for its members."} Machines have to sign in again. ${sells ? "Cancelled plans stay cancelled and blocked addresses stay blocked." : "Blocked addresses stay blocked."}`}
      target={c.id}
      submitLabel="Lift ban"
      pendingLabel="Lifting ban…"
      run={(h) =>
        operatorAction("POST", `/v1/admin/${c.kind}/${encodeURIComponent(c.id)}/unban`, h, { revision: c.revision })
      }
    />
  )
}
