"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { TextField } from "@/components/fields"
import type { DialogControl, RowAction } from "@/components/row-menu"
import { operatorAction, type Schemas } from "@/lib/api"
import { slug } from "@/lib/servers"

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
        label="Name in addresses"
        value={id}
        onChange={setTyped}
        wrong={id !== "" && !ok}
        hint={
          id !== "" && !ok ? "Lowercase letters, numbers and dashes, starting with a letter." : "It can’t change later."
        }
      />
    </ActionDialog>
  )
}

function RenameDialog({ region, ...control }: { region: Region } & DialogControl) {
  const [name, setName] = useState(region.display_name)
  return (
    <ActionDialog
      {...control}
      title={`Rename ${region.display_name}`}
      target={region.id}
      submitLabel="Save"
      valid={name.trim() !== ""}
      run={(h) =>
        operatorAction("POST", path(region, "update"), h, { revision: region.revision, display_name: name.trim() })
      }
    >
      <TextField label="Name" value={name} onChange={setName} maxLength={80} hint="What users see." />
    </ActionDialog>
  )
}

/** Everything that can be done to a region, for the menu on its page. */
export function regionActions(region: Region, removed: () => void): RowAction[] {
  const body = { revision: region.revision }
  return [
    { key: "rename", label: "Rename", dialog: (c) => <RenameDialog {...c} region={region} /> },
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
                description="Its nodes go out of service and everyone on them moves to other regions now. You can turn it on again and put the nodes back."
                target={region.id}
                destructive
                reason
                confirmName={region.display_name}
                submitLabel="Turn off"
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
          run={(h) => operatorAction("DELETE", path(region), h)}
          onDone={removed}
        />
      ),
    },
  ]
}
