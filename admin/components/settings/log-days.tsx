"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Label } from "@/components/label"
import { Facts, Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { operatorAction, useApiQuery, type Schemas } from "@/lib/api"
import { useEditing } from "@/lib/use-editing"

type Days = Schemas["LogDays"]

const path = "/v1/admin/settings/logs"

/** How long the audit log and the network log are kept. */
export function LogDays() {
  const query = useApiQuery<Days>(["log-days"], path)
  const [editing, setEditing] = useEditing(query)
  const days = query.data
  return (
    <Panel
      title="Logs"
      action={
        days && (
          <Button size="lg" variant="outline" onClick={() => setEditing(true)}>
            Change
          </Button>
        )
      }
    >
      {query.isError && !days ? (
        <ErrorBlock what="how long logs are kept" error={query.error} retry={() => query.refetch()} />
      ) : !days ? (
        <Skeleton className="h-20 w-full" />
      ) : (
        <Facts
          single
          rows={[
            ["Audit log", kept(days.audit_days)],
            ["Network log", kept(days.network_days)],
          ]}
        />
      )}
      {days && editing && <EditDialog open onOpenChange={setEditing} saved={days} />}
    </Panel>
  )
}

const kept = (days: number) => (days === 1 ? "Kept for 1 day" : `Kept for ${days} days`)

const whole = (text: string) => (/^\d{1,4}$/.test(text.trim()) ? Number(text) : NaN)

function EditDialog({ saved, ...control }: DialogControl & { saved: Days }) {
  const [audit, setAudit] = useState(String(saved.audit_days))
  const [network, setNetwork] = useState(String(saved.network_days))
  const [sure, setSure] = useState(false)
  const days = { audit_days: whole(audit), network_days: whole(network) }
  const deletes = days.audit_days < saved.audit_days || days.network_days < saved.network_days
  const valid =
    days.audit_days >= 30 && days.audit_days <= 3650 && days.network_days >= 1 && days.network_days <= days.audit_days
  return (
    <ActionDialog
      {...control}
      title="Change how long logs are kept"
      target="log-days"
      destructive={deletes}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={valid && (!deletes || sure)}
      run={(h) => operatorAction("PUT", path, h, { ...days, delete_older: deletes && sure })}
    >
      <TextField label="Audit log, days" inputMode="numeric" hint="30 to 3650" value={audit} onChange={setAudit} />
      <TextField
        label="Network log, days"
        inputMode="numeric"
        hint="At most as long as the audit log"
        value={network}
        onChange={setNetwork}
      />
      {deletes && (
        <Label className="flex items-center gap-2 text-sm">
          <Checkbox checked={sure} onCheckedChange={(on) => setSure(on === true)} />
          Delete older entries for good
        </Label>
      )}
    </ActionDialog>
  )
}
