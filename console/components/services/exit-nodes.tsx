"use client"

import { PlusIcon, SignpostIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useMachine, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { useLastCount } from "@/lib/last-count"
import { allowRuleHref } from "@/lib/policy-rule"
import { queryKeys } from "@/lib/query-keys"
import { setExitNode } from "@/lib/services"
import { useShellHtml } from "@/lib/use-shell-state"
import { useWorkspaceId } from "@/lib/workspace"
import { CommandBlock } from "@/components/add-machine-dialog"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { MachineDot } from "@/components/machine-status"
import { RememberedEmpty } from "@/components/remembered-empty"
import { SectionHeading, SettingRow } from "@/components/section"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Switch } from "@/components/ui/switch"

/** Offers one machine as an exit node and, once it is, says how to use it, what goes through it and who may. */
export function ExitNode({ machine, loading = false }: { machine: Machine; loading?: boolean }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const team = workspace?.kind === "team"
  const admin = workspace?.role === "owner" || workspace?.role === "admin"
  const toggle = useMutation({
    mutationFn: (next: boolean) => setExitNode(machine.id, next),
    onSuccess: ({ offered }) => {
      queryClient.setQueryData<Machine>(queryKeys.machine(machine.id), (current) =>
        current ? { ...current, exit_node_offered: offered } : current,
      )
      // The list of exit nodes on the Services tab.
      return queryClient.invalidateQueries({ queryKey: queryKeys.machines(workspace?.id ?? ""), exact: true })
    },
  })
  const offered = toggle.isPending ? toggle.variables : machine.exit_node_offered === true
  return (
    <div className="flex flex-col text-sm">
      <SettingRow
        label="Offer this machine as an exit node"
        htmlFor={`exit-node-${machine.id}`}
        description="Then you can browse the internet through it, from wherever you are."
      >
        <Switch
          id={`exit-node-${machine.id}`}
          aria-label="Offer this machine as an exit node"
          checked={offered}
          disabled={loading || !machine.can_manage || toggle.isPending}
          onCheckedChange={(next) => toggle.mutate(next)}
        />
      </SettingRow>
      {toggle.isError && (
        <p className="py-3 text-destructive">
          <ErrorMessage error={toggle.error} />
        </p>
      )}
      {offered && !loading && (
        <div className="flex flex-col gap-4 pt-4">
          <div className="flex flex-col gap-1.5">
            <p>On the computer you browse from</p>
            <CommandBlock command={`pb exit use ${machine.alias}${team ? ` --workspace ${workspace.id}` : ""}`} />
            <p className="mt-1.5">To go back to your own network</p>
            <CommandBlock command="pb exit off" />
            <p className="mt-1.5 text-muted-foreground">
              Or choose {machine.alias} or None under Exit Node in the Paperboat menu bar or tray app.
            </p>
          </div>
          <div className="flex flex-col gap-0.5">
            <p>On your phone</p>
            <p className="text-muted-foreground">
              In the Paperboat app, turn on the VPN and choose {machine.alias} under Exit node.
            </p>
          </div>
          <div className="flex flex-col gap-0.5">
            <p>What goes through it</p>
            <p className="text-muted-foreground">
              Web browsing and apps that use the system proxy. Other apps stay on your own network; on a phone, every app
              goes through it. If {machine.alias} is offline, that traffic stops instead of going out directly.
            </p>
            <p className="text-xs text-muted-foreground">
              For an app that asks for a proxy address, <code className="font-mono">pb exit status</code> shows a SOCKS5
              one.
            </p>
          </div>
          {team && (
            <div className="flex items-center justify-between gap-4">
              <p className="text-muted-foreground">Its owner, and people an access rule allows, can use it.</p>
              {admin && (
                <Button
                  variant="outline"
                  size="lg"
                  render={<Link href={allowRuleHref(workspace.id, "exit_node", `machine:${machine.alias}`)} />}
                  nativeButton={false}
                >
                  Allow others
                </Button>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

/** The machines of the workspace you can browse through, on the Services tab. `onOffer` opens New service on that choice. */
export function ExitNodes({ onOffer }: { onOffer: () => void }) {
  const machines = useMachines(30_000)
  const [openId, setOpen] = useState<string | null>(null)
  const open = useMachine(openId).data
  const offered = machines.data
    ?.filter((machine) => machine.exit_node_offered)
    .sort((a, b) => Number(b.online) - Number(a.online) || a.alias.localeCompare(b.alias))
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`exit-nodes:${workspaceId}`, offered?.length)
  const shellHtml = useShellHtml()
  // Whether there were none last time: they load as the empty state then, not as a table.
  const lastEmpty = useLastCount(`exit-nodes-empty:${workspaceId}:`, offered && Number(offered.length === 0))
  const offer = (
    <Button size="lg" variant="outline" onClick={onOffer}>
      <PlusIcon data-icon="inline-start" />
      Offer a machine
    </Button>
  )
  const form = (empty: boolean) => (
    <div className="flex flex-col gap-3">
      <SectionHeading
        title="Exit nodes"
        info={{
          title: "Browse through a machine",
          body: "Your web browsing goes out to the internet from there, as if you were sitting at it.",
        }}
        action={!empty && offer}
      />
      {empty ? (
        <Empty className="py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <SignpostIcon />
            </EmptyMedia>
            <EmptyTitle>Browse through a machine</EmptyTitle>
            <EmptyDescription>
              An exit node is a machine your web browsing goes out through, as if you were sitting at it.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{offer}</EmptyContent>
        </Empty>
      ) : (
        <table className="w-full table-fixed border-t border-divider text-sm">
          <colgroup>
            <col />
            <col className="hidden w-[20%] sm:table-column" />
            <col className="w-36" />
          </colgroup>
          <thead className="sr-only">
            <tr>
              <th>Machine</th>
              <th className="hidden sm:table-cell">Status</th>
              <th>Use</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {machines.isPending && (
              <TableRowsSkeleton
                rows={lastRows || 1}
                columns={[{ bar: "w-28", dot: true }, { className: "hidden sm:table-cell", bar: "w-14" }, { empty: true }]}
              />
            )}
            {offered?.map((machine) => (
              <tr key={machine.id} className="[&>td]:h-14 [&>td]:px-3">
                <td>
                  <div className="flex h-[1lh] min-w-0 items-center gap-2">
                    <Link href={`/machines/${machine.id}/services#exit-node`} className="min-w-0 font-medium hover:underline">
                      <span className="block truncate-x trim-cap">{machine.alias}</span>
                    </Link>
                    <MachineDot machine={machine} />
                  </div>
                </td>
                <td className="hidden text-muted-foreground sm:table-cell">{machine.online ? "Online" : "Offline"}</td>
                <td className="text-right">
                  <Button variant="outline" aria-label={`How to use ${machine.alias}`} onClick={() => setOpen(machine.id)}>
                    How to use it
                  </Button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
  return (
    <section id="exit-nodes-list" className="flex flex-col gap-3">
      {shellHtml ? (
        <RememberedEmpty name="exit-nodes-empty" empty={form(true)}>
          {form(false)}
        </RememberedEmpty>
      ) : (
        form(offered ? offered.length === 0 : machines.isPending && lastEmpty === 1)
      )}
      {machines.isError && <LoadError what="exit nodes" error={machines.error} retry={() => machines.refetch()} />}
      <Dialog open={Boolean(open)} onOpenChange={(next) => !next && setOpen(null)}>
        <DialogContent className="gap-4 sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Browse through {open?.alias}</DialogTitle>
          </DialogHeader>
          {open && <ExitNode machine={open} />}
        </DialogContent>
      </Dialog>
    </section>
  )
}
