"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { futureTime, TextField, UntilField } from "@/components/fields"
import type { DialogControl } from "@/components/row-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/label"
import { operatorAction, useApiQuery, useFeature, type Data } from "@/lib/api"
import { mails } from "@/lib/customers"
import { useNow } from "@/lib/use-now"

export const isIP = (text: string) => /^(\d{1,3}(\.\d{1,3}){3}|[0-9a-f]*:[0-9a-f:.]*)(\/\d{1,3})?$/i.test(text)
export const isAddress = (text: string) => /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,}$/.test(text)

/** Take a tunnel's address off the internet; `report` closes the abuse report it answers. */
export function BlockAddressDialog({
  address,
  report,
  ...control
}: { address: string; report?: string } & DialogControl) {
  const [legal, setLegal] = useState(false)
  const own = useFeature("own_accounts")
  // An address blocked before keeps its row: the block continues from there.
  const before = useApiQuery<Data<"/v1/admin/blocks">>(
    ["blocks-of", address],
    `/v1/admin/blocks?state=ended&q=${encodeURIComponent(address)}`,
  )
  const revision = before.data?.items.find((b) => b.kind === "address" && b.value === address)?.revision ?? 1
  return (
    <ActionDialog
      {...control}
      wide
      title={`Block ${address}`}
      description={`Visitors see a notice instead of the app. You can unblock it.${report ? " The report is closed." : ""}`}
      target={address}
      destructive
      reason="sent"
      mail={(reason) => mails.blocked(address, reason, own)}
      confirmName={address}
      submitLabel="Block"
      pendingLabel="Blocking…"
      valid={!before.isPending}
      run={(h) =>
        operatorAction("POST", `/v1/admin/publications/${encodeURIComponent(address)}/block`, h, {
          revision,
          legal,
          ...(report && { report_id: report }),
        })
      }
    >
      <Label className="flex items-center gap-2 text-sm">
        <Checkbox checked={legal} onCheckedChange={(v) => setLegal(v === true)} />A court or authority asked for it
      </Label>
    </ActionDialog>
  )
}

/** Refuse sign-ups and sign-ins from an IP address or range. */
export function BlockIPDialog({ address, ...control }: { address: string } & DialogControl) {
  const [until, setUntil] = useState("")
  const now = useNow()
  const ends = futureTime(until, now)
  return (
    <ActionDialog
      {...control}
      title={`Block ${address}`}
      description="Nobody can sign up or sign in from it. Who is signed in stays signed in."
      target="ip-blocks"
      destructive
      reason
      submitLabel="Block"
      pendingLabel="Blocking…"
      valid={ends !== undefined}
      run={(h) => operatorAction("POST", "/v1/admin/ip-blocks", h, { cidr: address, ...(ends && { ends_at: ends }) })}
    >
      <UntilField value={until} onChange={setUntil} now={now} forever="Empty keeps it until you unblock it." />
    </ActionDialog>
  )
}

/** The Block button: one field that takes an address of a tunnel or an IP. */
export function BlockDialog({ admin, ...control }: { /** Only admins block IPs. */ admin: boolean } & DialogControl) {
  const [typed, setTyped] = useState("")
  const [chosen, setChosen] = useState("")
  if (chosen)
    return isIP(chosen) ? (
      <BlockIPDialog {...control} address={chosen} />
    ) : (
      <BlockAddressDialog {...control} address={chosen} />
    )
  const value = typed
    .trim()
    .replace(/^https?:\/\//, "")
    .replace(/^([^/]*[a-z][^/]*)\/.*$/, "$1")
  const ip = isIP(value)
  const ok = isAddress(value) || (ip && admin)
  const problem =
    ip && !admin
      ? "Only an admin can block an IP."
      : typed && !ok
        ? `Enter a full address like shop.example.com${admin ? ", or an IP or range" : ""}.`
        : undefined
  return (
    <ActionDialog
      {...control}
      title="Block an address or IP"
      target="block"
      submitLabel="Continue"
      pendingLabel="Continuing…"
      valid={ok}
      keepOpen
      run={async () => setChosen(value)}
    >
      <TextField
        label={admin ? "Address or IP" : "Address"}
        value={typed}
        lowercase
        onChange={setTyped}
        autoComplete="off"
        spellCheck={false}
        placeholder={admin ? "shop.example.com or 203.0.113.0/24" : "shop.example.com"}
        wrong={Boolean(problem)}
        hint={problem ?? "The address of a tunnel blocks that tunnel; an IP or range blocks sign-ins from it."}
      />
    </ActionDialog>
  )
}
