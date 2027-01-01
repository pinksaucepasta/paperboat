"use client"

import { ArrowsClockwiseIcon, DownloadSimpleIcon, PauseIcon, PlayIcon, TrashIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { useFeature, operatorAction, type ActionHeaders } from "@/lib/api"
import { serverPath } from "@/components/regions/selfhost"
import { count } from "@/lib/format"
import { nothingElse, onNodes, sum, updateOf, type Node, type SelfhostServer, type Server } from "@/lib/servers"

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

/** Removing a node: why it goes, its ID typed, and one request that takes both its jobs. */
export function RemoveDialog({
  row,
  only,
  ...control
}: { row: Server; only: boolean } & Omit<
  React.ComponentProps<typeof ActionDialog>,
  "title" | "target" | "submitLabel" | "pendingLabel" | "run"
>) {
  const { server, nodes, host, name } = row
  const machines = sum(nodes, (n) => n.carriers)
  const pbh = useFeature("pbh")
  const after = pbh
    ? "Afterwards run pbh uninstall on it, or, if the machine runs your server too, take node out of PAPERBOAT_PARTS and run pbh apply."
    : "If pbh installed it, run pbh uninstall on it."
  // Two nodes can have one name: what is typed must name one of them.
  const label = server?.id ?? (host.split(".")[0] || name)
  return (
    <ActionDialog
      {...control}
      title={`Remove ${label}?`}
      description={`${machines > 0 ? `${count(machines, "machine still uses", "machines still use")} it and lose it now${only ? "" : ": take it out of service first"}. ` : ""}${only ? `${nothingElse} ` : ""}It can’t come back; add it again as a new node. ${after}`}
      target={server?.server_id ?? nodes[0].id}
      destructive
      reason
      confirmName={label}
      submitLabel="Remove"
      pendingLabel="Removing…"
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
      pendingLabel="Updating…"
      run={(h) => operatorAction("POST", `${serverPath(server.server_id)}/update`, h, {})}
    />
  )
}

/** What an admin can do to a node: in the row's menu all of it; its panel has Update and Remove of its own. */
export function serverActions(row: Server, only: boolean, inPanel = false): RowAction[] {
  const { nodes, server, name, host } = row
  const on = onNodes(row)
  const out = on.filter((n) => n.drained)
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
                pendingLabel="Putting back…"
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
                pendingLabel="Checking…"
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
                description={`${only ? `${nothingElse} ` : machines > 0 ? `${count(machines, "machine moves", "machines move")} to other nodes within 90 seconds. ` : ""}You can put it back.`}
                target={target}
                destructive
                reason
                submitLabel="Take out"
                pendingLabel="Taking out…"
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
            dialog: (c: DialogControl) => <RemoveDialog {...c} row={row} only={only} />,
          },
        ]
      : []),
  ]
}
