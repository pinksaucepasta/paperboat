"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { TextField } from "@/components/fields"
import type { DialogControl } from "@/components/row-menu"
import { operatorAction } from "@/lib/api"
import { mainCommand } from "@/lib/servers"

const code = { type: "text", autoComplete: "off", spellCheck: false, className: "font-mono" } as const

/** Add another server of the control plane itself. */
export function AddMainServerDialog(control: DialogControl) {
  const [region, setRegion] = useState("")
  const [number, setNumber] = useState("1")
  const [host, setHost] = useState("")
  const [secret, setSecret] = useState("")
  const ready = /^[a-z][a-z0-9-]{0,62}$/.test(region) && /^\d{1,2}$/.test(number) && host !== ""
  const address = `${host}:7277`
  return (
    <ActionDialog
      {...control}
      wide
      title="Add an API server"
      target={address}
      submitLabel="Add server"
      pendingLabel="Adding server…"
      valid={ready && secret.trim() !== ""}
      run={(h) => operatorAction("POST", "/v1/admin/server-nodes/enrollments", h, { address, code: secret.trim() })}
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <TextField
          label="Region"
          value={region}
          onChange={(v) => setRegion(v.trim().toLowerCase())}
          placeholder="helsinki"
        />
        <TextField label="Number in that region" value={number} onChange={setNumber} inputMode="numeric" />
      </div>
      <TextField
        label="Its name in the DNS"
        value={host}
        onChange={(v) => setHost(v.trim())}
        placeholder="server-3.example.com"
      />
      <div className="flex flex-col gap-2 text-sm">
        <span className="text-xs font-medium">Run this command on the new server</span>
        {ready ? (
          <CommandBlock command={mainCommand(region, number, host)} />
        ) : (
          <p className="rounded-lg bg-muted px-3.5 py-3 text-xs text-muted-foreground">
            Fill in the fields above first.
          </p>
        )}
      </div>
      <TextField
        label="The code it printed"
        value={secret}
        onChange={setSecret}
        hint="The code works once, for 15 minutes."
        {...code}
      />
      <div className="flex flex-col gap-2 text-sm">
        <span className="text-xs font-medium">Once it is added, start it there</span>
        <CommandBlock command="paperboat-server serve --config /etc/paperboat/node.json" />
      </div>
    </ActionDialog>
  )
}
