"use client"

import {
  ArrowsLeftRightIcon,
  DesktopIcon,
  InfoIcon,
  PencilSimpleIcon,
  TerminalIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useState } from "react"
import { toast } from "sonner"
import { copyText } from "@/lib/clipboard"
import { inVault, precedence, removeFrom, type Place } from "@/lib/envvault/places"
import { CopyText } from "@/components/copy-button"
import { lowerFirst, useEnvChange, type EnvDialog, type Item } from "@/components/environment/env-dialogs"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Table } from "@/components/data-table"

export type Row = Item & {
  /** On one machine: the places whose value this one replaces there. */
  replaces?: Place[]
  /** The same name is on the row above, set for a closer place. */
  repeated?: boolean
  /** A team variable the user may read and not change. */
  readOnly?: boolean
}

/**
 * Variables with where each is set. Values stay hidden: clicking one opens the change dialog. `places` is off in a
 * recipe vault, where everything has one place.
 */
export function EnvTable({
  rows,
  label,
  places = true,
  showCommand,
  empty,
  skeletonRows,
  onOpen,
}: {
  /** Undefined while they load. */
  rows: Row[] | undefined
  label: (place: Place) => string
  places?: boolean
  /** The command that prints a value on a machine, where there is one. */
  showCommand?: (name: string) => string
  /** One line when nothing matches the search. */
  empty: string
  skeletonRows?: number
  onOpen: (dialog: EnvDialog) => void
}) {
  return (
    <Table
      lastLine
      items={rows}
      rowKey={(row) => `${row.name} ${label(row.place)}`}
      rowProps={(row) => ({ "data-variable": row.name })}
      menu={(row, draw) => (
        <VariableMenu row={row} label={label} showCommand={showCommand} onOpen={onOpen} draw={draw} />
      )}
      empty={empty}
      placeholders={skeletonRows || 3}
      columns={[
        {
          header: "Name",
          bar: "w-40",
          second: places ? "w-24 sm:hidden" : undefined,
          cell: (row) => (
            <div className="flex min-w-0 flex-col items-start">
              <CopyText
                value={row.name}
                className={row.repeated ? "font-mono text-sm text-muted-foreground" : "font-mono text-sm font-medium"}
              />
              {places && (
                <span className="max-w-full truncate text-xs text-muted-foreground sm:hidden">
                  {[label(row.place), insteadOf(row, label)].filter(Boolean).join(", ")}
                </span>
              )}
            </div>
          ),
        },
        {
          header: "Value",
          className: "w-24 sm:w-32 xl:w-[13%]",
          bar: "w-14",
          cell: (row) => (
            <Tooltip>
              <TooltipTrigger
                render={
                  <button
                    type="button"
                    aria-label={
                      row.readOnly
                        ? `Value of ${row.name}, hidden`
                        : `Change ${row.name}, ${lowerFirst(label(row.place))}`
                    }
                    className="relative z-10 rounded-sm font-mono text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
                    onClick={() => !row.readOnly && onOpen({ kind: "change", item: row })}
                  />
                }
              >
                ••••••
              </TooltipTrigger>
              <TooltipContent className="max-w-60 py-2">
                Encrypted, so a saved value can’t be shown here.{!row.readOnly && " Click to change it."}
              </TooltipContent>
            </Tooltip>
          ),
        },
        places && {
          header: "Set for",
          info: (
            <Tooltip>
              <TooltipTrigger
                render={<span className="inline-flex hover:text-foreground" aria-label="Which value wins" />}
              >
                <InfoIcon className="size-3.5" />
              </TooltipTrigger>
              <TooltipContent className="max-w-72 py-2">{precedence}</TooltipContent>
            </Tooltip>
          ),
          className: "hidden w-[36%] sm:table-cell",
          cellClassName: "text-foreground",
          bar: "w-32",
          cell: (row) => {
            const instead = insteadOf(row, label)
            return (
              <div className="flex min-w-0 flex-col">
                <span className="truncate">{label(row.place)}</span>
                {instead && <span className="truncate text-xs text-muted-foreground">{instead}</span>}
              </div>
            )
          },
        },
      ]}
    />
  )
}

/** The places whose value this one replaces, in words. */
const insteadOf = ({ replaces = [] }: Row, label: (place: Place) => string) =>
  replaces.length > 0 && `instead of ${replaces.map((other) => lowerFirst(label(other))).join(" and ")}`

function VariableMenu({
  row,
  label,
  showCommand,
  onOpen,
  draw,
}: {
  row: Row
  label: (place: Place) => string
  showCommand?: (name: string) => string
  onOpen: (dialog: EnvDialog) => void
  draw: (menu: React.ReactNode) => React.ReactElement
}) {
  const [removing, setRemoving] = useState(false)
  const { name, place, readOnly } = row
  const command = showCommand?.(name)
  const vault = inVault(place)
  const remove = useEnvChange(
    () => removeFrom(place, name),
    () => `${name} removed`,
    () => setRemoving(false),
  )
  const entries: Entry[] = [
    !readOnly && {
      kind: "item" as const,
      label: "Change value",
      icon: PencilSimpleIcon,
      onSelect: () => onOpen({ kind: "change", item: row }),
    },
    !vault &&
      !place.machine && {
        kind: "item" as const,
        label: "Set differently on a machine",
        icon: DesktopIcon,
        onSelect: () => onOpen({ kind: "add", name, machine: null }),
      },
    {
      kind: "item" as const,
      label: "Copy or move",
      icon: ArrowsLeftRightIcon,
      onSelect: () => onOpen({ kind: "copy", item: row }),
    },
    command !== undefined && {
      kind: "item" as const,
      label: "Copy command to show it",
      icon: TerminalIcon,
      onSelect: () =>
        void copyText(command).then((done) =>
          done
            ? toast.success("Command copied", { description: "Run it on a machine that has the variable." })
            : toast.error("Couldn’t copy"),
        ),
    },
    !readOnly && { kind: "separator" as const },
    !readOnly && {
      kind: "item" as const,
      label: "Remove",
      icon: TrashIcon,
      destructive: true,
      onSelect: () => setRemoving(true),
    },
  ].filter((entry) => entry !== false)
  const where = label(place)
  return (
    <RowMenus
      label={`Actions for ${name}, ${lowerFirst(where)}`}
      entries={entries}
      row={draw}
      dialogs={
        <ConfirmAction
          open={removing}
          onOpenChange={setRemoving}
          title={`Remove ${name}?`}
          description={
            vault
              ? `It is deleted from ${place.vault}.`
              : `It is no longer set for ${lowerFirst(where)}. Open terminals keep it.`
          }
          action="Remove"
          pending="Removing…"
          mutation={{ mutationFn: () => remove.mutateAsync() }}
        />
      }
    />
  )
}
