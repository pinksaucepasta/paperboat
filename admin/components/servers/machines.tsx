"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { Copied, Facts, Panel } from "@/components/page"
import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { LevelDot } from "@/components/problems/level-dot"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"
import { Label } from "@/components/label"
import { useFeature, ApiError, operatorAction, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { fullestDisk, machineProblemState, partNames, runs, sortedProblems } from "@/lib/main-servers"
import { useUrlParam } from "@/lib/url-state"
import { useCount } from "@/lib/last-count"
import { TextSkeleton } from "@/components/skeletons"

type Machine = Schemas["MainServer"]
type Part = Machine["parts"][number]
type Servers = Data<"/v1/admin/main-servers">
type Elsewhere = Servers["elsewhere"][number]

const elsewhereNames = { database: "Database", storage: "File storage" }
const used = (bytes: number, of: number) => `${formatBytes(bytes)} of ${formatBytes(of)}`

/** Every machine that runs a part of this installation, as its pbh reports it. */
export function InstallationMachines() {
  const admin = useCan("admin")
  const servers = useApiQuery<Servers>(["main-servers"], "/v1/admin/main-servers", 30_000)
  const [opened, setOpened] = useUrlParam("machine")
  const [adding, setAdding] = useState(false)
  const elsewhere = useCount("elsewhere", servers.data?.elsewhere.length)
  // A server without reports from its machines has no such list.
  if (servers.error instanceof ApiError && servers.error.code === "not_on_this_server") return null
  const machine = servers.data?.machines.find((each) => each.machine_id === opened)
  return (
    <Panel
      title="Servers"
      action={
        admin && (
          <Button size="lg" onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            Add server
          </Button>
        )
      }
    >
      {servers.isError && !servers.data ? (
        <ErrorBlock what="the servers" error={servers.error} retry={() => servers.refetch()} />
      ) : (
        <Table
          items={servers.data?.machines}
          placeholders={2}
          rowKey={(m) => m.machine_id}
          empty="No server has reported yet."
          columns={[
            {
              header: "Server",
              cell: (m) => {
                const problem = machineProblemState(m.open_problems)
                return (
                  <Name
                    onOpen={() => setOpened(m.machine_id)}
                    title={m.name}
                    state={
                      m.silent
                        ? { label: "Not reporting", bad: true }
                        : problem
                          ? {
                              label: problem.state,
                              bad: problem.tone === "now",
                              warn: problem.tone === "today",
                            }
                          : undefined
                    }
                  />
                )
              },
            },
            {
              header: "Runs",
              className: "hidden lg:table-cell xl:w-[25%]",
              cell: (m) => {
                const text = runs(m.parts)
                return (
                  <span className="block truncate" title={text}>
                    {text}
                  </span>
                )
              },
            },
            {
              header: "CPU",
              className: "hidden w-16 tabular-nums md:table-cell",
              cell: (m) => (m.cpu_percent !== undefined ? `${Math.round(m.cpu_percent)}%` : "—"),
            },
            {
              header: "Memory",
              className: "hidden w-36 tabular-nums xl:table-cell xl:w-[15%]",
              cell: (m) => {
                if (m.memory_bytes === undefined) return "—"
                const text = used(m.memory_used_bytes ?? 0, m.memory_bytes)
                return (
                  <span className="block truncate" title={text}>
                    {text}
                  </span>
                )
              },
            },
            { header: "Disk", className: "w-16 tabular-nums", cell: (m) => fullestDisk(m.disks) },
            {
              header: "Version",
              className: "hidden w-32 sm:table-cell xl:w-[13%]",
              cell: (m) => (
                <span className="block truncate font-mono text-code" title={m.version}>
                  {m.version}
                </span>
              ),
            },
            {
              header: "Last report",
              className: "w-28 xl:w-[12%]",
              cell: (m) => (m.last_report_at ? <Time iso={m.last_report_at} relative /> : "Never"),
            },
          ]}
        />
      )}
      {servers.data && servers.data.elsewhere.length > 0 && <ElsewhereList items={servers.data.elsewhere} />}
      {servers.isPending && elsewhere > 0 && (
        <div>
          {Array.from({ length: elsewhere }, (_, n) => (
            <div key={n} className="flex h-12 items-center gap-3 border-b border-divider">
              <TextSkeleton className="w-24" />
              <TextSkeleton className="w-28" />
            </div>
          ))}
        </div>
      )}
      {machine && <MachineDialog machine={machine} admin={admin} close={() => setOpened("")} />}
      {adding && <AddMachine open onOpenChange={setAdding} />}
    </Panel>
  )
}

/** A database or storage that pbh does not run: only what the server itself can see of it. */
function ElsewhereList({ items }: { items: Elsewhere[] }) {
  return (
    <ul className="flex flex-col" data-elsewhere>
      {items.map((each) => (
        <li key={each.kind} className="flex min-h-12 items-center gap-3 border-b border-divider text-sm">
          <span className="flex shrink-0 font-medium">
            <WithDot
              capitals
              dot={
                <HoverTip
                  label={each.reachable ? "Reachable" : "Not reachable"}
                  content={<StatusDot online={each.reachable} bad={!each.reachable} />}
                />
              }
            >
              {elsewhereNames[each.kind]}
            </WithDot>
          </span>
          <HoverTip
            label={each.address}
            className="-my-1.5 min-w-0 text-muted-foreground"
            content={<span className="truncate">{each.address}</span>}
          />
          {!each.reachable && <span className="shrink-0 text-destructive">Not reachable</span>}
          <span className="ml-auto truncate text-muted-foreground max-lg:hidden">
            {[
              each.answer_ms !== undefined && `${Math.round(each.answer_ms)} ms`,
              each.version,
              each.size_bytes !== undefined && formatBytes(each.size_bytes),
              each.connections !== undefined && `${each.connections} connections`,
            ]
              .filter(Boolean)
              .join(", ")}
          </span>
        </li>
      ))}
    </ul>
  )
}

function MachineDialog({ machine: m, admin, close }: { machine: Machine; admin: boolean; close: () => void }) {
  const [removing, setRemoving] = useState(false)
  const openProblems = sortedProblems(m.open_problems)
  return (
    <Dialog open onOpenChange={(open) => !open && close()}>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{m.name}</DialogTitle>
        </DialogHeader>
        {openProblems.length > 0 && (
          <ul className="divide-y divide-divider border-t border-divider" data-machine-problems={openProblems.length}>
            {openProblems.map((problem) => (
              <li key={problem.problem_id} className="flex items-start gap-3 py-2.5 text-sm">
                <LevelDot tone={problem.level} />
                <span className="flex min-w-0 flex-1 flex-col gap-0.5 wrap-anywhere">
                  <span className="font-medium">{problem.title}</span>
                  {problem.detail && <span className="text-xs text-muted-foreground">{problem.detail}</span>}
                </span>
              </li>
            ))}
          </ul>
        )}
        <Facts
          single
          rows={[
            ["Runs", runs(m.parts), true],
            ["Address", <Copied key="a" value={m.address} />],
            [
              "Version",
              <span key="v" className="font-mono text-code">
                {m.version}
              </span>,
            ],
            ["Last report", m.last_report_at ? <Time key="r" iso={m.last_report_at} relative /> : "Never"],
            m.cpu_percent !== undefined && ["CPU", `${Math.round(m.cpu_percent)}%`],
            m.memory_bytes !== undefined && ["Memory", used(m.memory_used_bytes ?? 0, m.memory_bytes)],
            ...m.disks.map(
              (disk) => [`Disk ${disk.path}`, used(disk.used_bytes, disk.bytes)] as [string, React.ReactNode],
            ),
            // One label: a certificate's name is too long for the label column.
            m.certificates.length > 0 && [
              "Certificates",
              <span key="c" className="flex min-w-0 flex-col">
                {m.certificates.map((cert) => (
                  <span key={cert.name} className="flex min-w-0 gap-x-1">
                    <span className="min-w-0 truncate" title={cert.name}>
                      {cert.name},
                    </span>
                    <span className="shrink-0">
                      expires <Time iso={cert.expires_at} relative />
                    </span>
                  </span>
                ))}
              </span>,
            ],
            // A machine that has not reported yet says nothing about backups or files.
            m.parts.includes("database") && m.last_report_at !== undefined && ["Backups", m.backup ? "On" : "Off"],
            m.backup?.last_good_at !== undefined && [
              "Last backup",
              <Time key="b" iso={m.backup.last_good_at} relative />,
            ],
            m.backup?.message !== undefined && [
              "Backup problem",
              <span key="m" className="wrap-anywhere text-destructive" data-sentence>
                {m.backup.message}
              </span>,
              true,
            ],
            m.storage_folder !== undefined && [
              "Folder to back up files",
              <Copied key="f" value={m.storage_folder ?? ""} />,
            ],
          ]}
        />
        {admin && !m.parts.includes("server") && (
          <DangerButton className="self-start" onClick={() => setRemoving(true)}>
            Remove server
          </DangerButton>
        )}
        {removing && (
          <ActionDialog
            open
            onOpenChange={setRemoving}
            title={`Remove ${m.name}?`}
            description="It stops being part of this installation."
            target={m.machine_id}
            destructive
            confirmName={m.name}
            submitLabel="Remove"
            pendingLabel="Removing…"
            run={(h) => operatorAction("DELETE", `/v1/admin/main-servers/${encodeURIComponent(m.machine_id)}`, h)}
            onDone={close}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

/** What a command adds. A node is added under Regions; the database is there before the server. */
const offered: Part[] = ["console", "admin", "storage", "tracker", "watcher"]

type Code = { command: string; expires_at: string }

/** Choose what the machine runs, get the one command, run it there. */
function AddMachine({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const [parts, setParts] = useState<Part[]>([])
  const [code, setCode] = useState<Code>()
  const pbh = useFeature("pbh")
  const pages = parts.filter((part) => part === "console" || part === "admin")
  if (code)
    return (
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="gap-4 sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>Run this command on the new server</DialogTitle>
          </DialogHeader>
          <CommandBlock command={code.command} wrap />
          <p className="text-sm text-muted-foreground">
            It works once, until <Time iso={code.expires_at} />.
          </p>
          {pbh && pages.length > 0 && (
            <p className="text-sm text-muted-foreground">
              Moving it from another server? It stays there until the new one is ready. Then take{" "}
              <span className="font-mono text-code">{pages.join(",")}</span> out of PAPERBOAT_PARTS there and run{" "}
              <span className="font-mono text-code">pbh apply</span>.
            </p>
          )}
          {parts.includes("storage") && (
            <p className="text-sm text-muted-foreground">
              New files are stored there from then on. Files stored until now stay where they are.
            </p>
          )}
        </DialogContent>
      </Dialog>
    )
  return (
    <ActionDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Add a server"
      target="main-servers"
      submitLabel="Get install command"
      pendingLabel="Getting install command…"
      keepOpen
      valid={parts.length > 0}
      run={async (h) => setCode(await operatorAction<Code>("POST", "/v1/admin/main-servers/join-codes", h, { parts }))}
    >
      <fieldset className="flex flex-col gap-2 text-sm">
        <legend className="mb-2 font-medium">What it runs</legend>
        {offered.map((part) => (
          <Label key={part} className="flex items-center gap-2">
            <Checkbox
              checked={parts.includes(part)}
              onCheckedChange={(on) => setParts(on === true ? [...parts, part] : parts.filter((each) => each !== part))}
            />
            {partNames[part]}
          </Label>
        ))}
      </fieldset>
      {parts.includes("tracker") && (
        <p className="text-sm text-muted-foreground">
          Paperboat is away for a few seconds when the new server joins, because its database restarts.
        </p>
      )}
    </ActionDialog>
  )
}
