"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { TextField } from "@/components/fields"
import type { DialogControl } from "@/components/row-menu"
import { operatorAction } from "@/lib/api"
import { mainCommand, validServerNumber } from "@/lib/servers"

const code = { type: "text", autoComplete: "off", spellCheck: false, className: "font-mono" } as const

/** Add another server of the control plane itself. */
/** A DNS name or an IPv4 address: what the server takes for a node's host. */
const validHost = (host: string) =>
  /^((25[0-5]|(2[0-4]|1\d|[1-9])?\d)\.){3}(25[0-5]|(2[0-4]|1\d|[1-9])?\d)$/.test(host) ||
  (host.length <= 253 && /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/.test(host))

export function AddMainServerDialog(control: DialogControl) {
  const [region, setRegion] = useState("")
  const [number, setNumber] = useState("1")
  const [host, setHost] = useState("")
  const [secret, setSecret] = useState("")
  // The server's rules (ee/servernodes).
  const badRegion = region !== "" && !/^[a-z][a-z0-9-]{0,23}$/.test(region)
  const badNumber = number !== "" && !validServerNumber(number)
  const badHost = host !== "" && !validHost(host)
  const ready = region !== "" && !badRegion && number !== "" && !badNumber && host !== "" && !badHost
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
          lowercase
          onChange={(v) => setRegion(v.trim())}
          wrong={badRegion}
          hint={badRegion ? "Letters, digits and dashes, starting with a letter. Up to 24." : undefined}
          placeholder="helsinki"
        />
        <TextField
          label="Number in that region"
          value={number}
          onChange={(v) => setNumber(v.trim())}
          inputMode="numeric"
          wrong={badNumber}
          hint={badNumber ? "A whole number from 1 to 64." : undefined}
        />
      </div>
      <TextField
        label="Its name in the DNS"
        value={host}
        lowercase
        onChange={(v) => setHost(v.trim())}
        wrong={badHost}
        hint={badHost ? "Use a full DNS name, like server-3.example.com." : undefined}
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
