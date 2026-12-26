"use client"

import {
  ArrowsClockwiseIcon,
  DownloadSimpleIcon,
  MapPinIcon,
  PauseIcon,
  PlayIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { TextField } from "@/components/fields"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { operatorAction, type ActionHeaders } from "@/lib/api"
import { serverPath } from "@/components/regions/selfhost"
import { count } from "@/lib/format"
import { onNodes, sum, updateOf, type Node, type SelfhostServer, type Server } from "@/lib/servers"

/** One action on both nodes of a server, one after the other; each keeps its own retry key, so trying again repeats nothing. */
async function onEach(
  nodes: Node[],
  h: ActionHeaders,
  action: string,
  body: (n: Node) => object = (n) => ({ revision: n.revision }),
) {
  for (const n of nodes)
    await operatorAction(
      "POST",
      `/v1/admin/nodes/${encodeURIComponent(n.id)}/${action}`,
      { ...h, target: n.id, key: `${h.key}-${n.id}`.slice(0, 128) },
      body(n),
    )
}

function CityDialog({ server, ...control }: { server: Server } & DialogControl) {
  const [city, setCity] = useState(server.nodes.find((n) => n.site)?.site ?? "")
  return (
    <ActionDialog
      {...control}
      title={`City of ${server.name}`}
      target={server.nodes[0].id}
      submitLabel="Save"
      valid={city.trim() !== ""}
      run={(h) => onEach(server.nodes, h, "site", () => ({ site: city.trim() }))}
    >
      <TextField
        label="City"
        value={city}
        onChange={setCity}
        maxLength={80}
        hint="The public status page shows it beside the region."
      />
    </ActionDialog>
  )
}

/** Removing a node: why it goes, its ID typed, and one request that takes both its jobs. */
export function RemoveDialog({
  row,
  ...control
}: { row: Server } & Omit<React.ComponentProps<typeof ActionDialog>, "title" | "target" | "submitLabel" | "run">) {
  const { server, nodes, host, name } = row
  const machines = sum(nodes, (n) => n.carriers)
  // Two nodes can be in one city: what is typed must name one of them.
  const label = server?.id ?? (host.split(".")[0] || name)
  return (
    <ActionDialog
      {...control}
      title={`Remove ${label}?`}
      description={`${machines > 0 ? `${count(machines, "machine still uses", "machines still use")} it and lose it now: take it out of service first. ` : ""}It can’t come back; add it again as a new node. Uninstall it on the node afterwards.`}
      target={server?.server_id ?? nodes[0].id}
      destructive
      reason
      confirmName={label}
      submitLabel="Remove"
      run={(h) => (server ? operatorAction("DELETE", serverPath(server.server_id), h) : onEach(nodes, h, "retire"))}
    />
  )
}

function UpdateDialog({ server, to, ...control }: { server: SelfhostServer; to: string } & DialogControl) {
  return (
    <ActionDialog
      {...control}
      title={`Update ${server.name} to ${to}?`}
      description="It starts within a minute and goes back to the old version by itself if the new one does not work."
      target={server.server_id}
      submitLabel="Update"
      run={(h) => operatorAction("POST", `${serverPath(server.server_id)}/update`, h, {})}
    />
  )
}

/** What an admin can do to a node: in the row's menu all of it; its panel has Update and Remove of its own. */
export function serverActions(row: Server, statusPage: boolean, inPanel = false): RowAction[] {
  const { nodes, server, name, host } = row
  const on = onNodes(row)
  const out = on.filter((n) => n.state === "draining" || (n.state === "offline" && !n.ready))
  const allOut = on.length > 0 && out.length === on.length
  const update = updateOf(row)
  const machines = sum(nodes, (n) => n.carriers)
  const target = nodes[0]?.id ?? server?.server_id ?? host
  return [
    ...(allOut
      ? [
          {
            key: "resume",
            label: "Put back in service",
            icon: PlayIcon,
            dialog: (c: DialogControl) => (
              <ActionDialog
                {...c}
                title={`Put ${name} back in service?`}
                description="It takes machines again as soon as it answers."
                target={target}
                submitLabel="Put back"
                run={(h) => onEach(out, h, "resume")}
              />
            ),
          },
        ]
      : []),
    ...(!inPanel && server && update.available && !update.running
      ? [
          {
            key: "update",
            label: `Update to ${update.available}`,
            icon: DownloadSimpleIcon,
            dialog: (c: DialogControl) => <UpdateDialog {...c} server={server} to={update.available!} />,
          },
        ]
      : []),
    ...(nodes.length > 0
      ? [
          ...(statusPage
            ? [
                {
                  key: "city",
                  label: "City on the status page",
                  icon: MapPinIcon,
                  dialog: (c: DialogControl) => <CityDialog {...c} server={row} />,
                },
              ]
            : []),
          {
            key: "check",
            label: "Check public address again",
            icon: ArrowsClockwiseIcon,
            dialog: (c: DialogControl) => (
              <ActionDialog
                {...c}
                title={`Check the public address of ${name}?`}
                description="We try to reach it from outside, as visitors do."
                target={target}
                submitLabel="Check"
                run={(h) =>
                  onEach(
                    nodes.filter((n) => n.ready),
                    h,
                    "verify-ingress",
                  )
                }
              />
            ),
          },
        ]
      : []),
    copyAction("address", host),
    ...(on.length > 0 && !allOut
      ? [
          {
            key: "drain",
            label: "Take out of service",
            icon: PauseIcon,
            destructive: true,
            dialog: (c: DialogControl) => (
              <ActionDialog
                {...c}
                title={`Take ${name} out of service?`}
                description={`${machines > 0 ? `${count(machines, "machine moves", "machines move")} to other nodes within 90 seconds. ` : ""}You can put it back.`}
                target={target}
                destructive
                reason
                submitLabel="Take out"
                run={(h) => onEach(on, h, "drain-move")}
              />
            ),
          },
        ]
      : []),
    ...(!inPanel
      ? [
          {
            key: "remove",
            label: "Remove node",
            icon: TrashIcon,
            destructive: true,
            dialog: (c: DialogControl) => <RemoveDialog {...c} row={row} />,
          },
        ]
      : []),
  ]
}
