"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { TextField } from "@/components/fields"
import { TitleInPlace } from "@/components/in-place"
import type { DialogControl, RowAction } from "@/components/row-menu"
import { RegionIdHint, regionIdLabel } from "@/components/selfhost/region-id-hint"
import { act, operatorAction, useCan, type Schemas } from "@/lib/api"
import { slug } from "@/lib/format"
import { nothingElse } from "@/lib/servers"

export type Region = Schemas["OperatorRegion"]

const path = (region: Region, action = "") =>
  `/v1/admin/regions/${encodeURIComponent(region.id)}${action && `/${action}`}`

export function AddRegionDialog({ onDone, ...control }: DialogControl & { onDone: (id: string) => void }) {
  const [name, setName] = useState("")
  const [typed, setTyped] = useState<string>()
  const id = typed ?? slug(name)
  const ok = /^[a-z][a-z0-9-]{0,62}$/.test(id)
  return (
    <ActionDialog
      {...control}
      title="Add a region"
      target={id || "region"}
      submitLabel="Add region"
      pendingLabel="Adding region…"
      valid={ok && name.trim() !== ""}
      run={(h) =>
        operatorAction("POST", `/v1/admin/regions/${encodeURIComponent(id)}/create`, h, {
          revision: 0,
          display_name: name.trim(),
        })
      }
      onDone={() => onDone(id)}
    >
      <TextField
        label="Name"
        value={name}
        onChange={setName}
        maxLength={80}
        placeholder="Europe"
        hint="What users see."
      />
      <TextField
        label={regionIdLabel}
        value={id}
        lowercase
        onChange={setTyped}
        wrong={id !== "" && !ok}
        hint={<RegionIdHint id={id} wrong={id !== "" && !ok} />}
      />
    </ActionDialog>
  )
}

/** The region's name, which is what people see; its ID is part of addresses and stays. */
export function RegionTitle({ region }: { region: Region }) {
  const queryClient = useQueryClient()
  return (
    <TitleInPlace
      name={region.display_name}
      canEdit={useCan("admin")}
      maxLength={80}
      save={async (display_name) => {
        await act("POST", path(region, "update"), region.id, { revision: region.revision, display_name })
        await queryClient.invalidateQueries()
      }}
    />
  )
}

/** Everything that can be done to a region, for the menu on its page. */
export function regionActions(region: Region, only: boolean, removed: () => void): RowAction[] {
  const body = { revision: region.revision }
  return [
    ...(region.enabled
      ? []
      : ([
          {
            key: "enable",
            label: "Turn on",
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Turn on ${region.display_name}?`}
                description="Nodes can be added again. Its nodes stay out of service until you put each back."
                target={region.id}
                submitLabel="Turn on"
                pendingLabel="Turning on…"
                run={(h) => operatorAction("POST", path(region, "enable"), h, body)}
              />
            ),
          },
          {
            key: "empty",
            label: "Move people away now",
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Move everyone out of ${region.display_name}?`}
                description="Who still uses it gets another region now. Who has no other region stays."
                target={region.id}
                reason
                submitLabel="Move"
                pendingLabel="Moving…"
                run={(h) => operatorAction("POST", path(region, "replace"), h, body)}
              />
            ),
          },
        ] satisfies RowAction[])),
    ...(region.enabled
      ? ([
          {
            key: "disable",
            label: "Turn off",
            destructive: true,
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Turn off ${region.display_name}?`}
                description={`Its nodes go out of service${only ? `. ${nothingElse}` : " and everyone on them moves to other regions now."} To undo it, turn the region on and put its nodes back in service.`}
                target={region.id}
                destructive
                reason
                confirmName={region.display_name}
                submitLabel="Turn off"
                pendingLabel="Turning off…"
                run={(h) => operatorAction("POST", path(region, "disable"), h, body)}
              />
            ),
          },
        ] satisfies RowAction[])
      : []),
    {
      key: "remove",
      label: "Remove region",
      destructive: true,
      dialog: (c) => (
        <ActionDialog
          {...c}
          title={`Remove ${region.display_name}?`}
          description="Only a region without nodes that nobody uses can be removed. It can’t be undone."
          target={region.id}
          destructive
          reason
          confirmName={region.display_name}
          submitLabel="Remove"
          pendingLabel="Removing…"
          run={(h) => operatorAction("DELETE", path(region), h)}
          onDone={removed}
        />
      ),
    },
  ]
}
