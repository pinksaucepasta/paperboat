"use client"

import { ArrowsLeftRightIcon, DesktopIcon, InfoIcon, PencilSimpleIcon, TerminalIcon, TrashIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { toast } from "sonner"
import { copyText } from "@/lib/clipboard"
import { inVault, precedence, removeFrom, type Place } from "@/lib/envvault/places"
import { CopyText } from "@/components/copy-button"
import { lowerFirst, useEnvChange, type EnvDialog, type Item } from "@/components/environment/env-dialogs"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus, type Entry } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"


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
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col />
        <col className="w-24 sm:w-32" />
        {places && <col className="hidden w-[36%] sm:table-column" />}
        <col className="w-12" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>Name</th>
          <th>Value</th>
          {places && (
            <th className="hidden sm:table-cell">
              <span className="inline-flex h-[1lh] items-center gap-1.5">
                <span className="trim-cap">Set for</span>
                <Tooltip>
                  <TooltipTrigger
                    render={<span className="inline-flex hover:text-foreground" aria-label="Which value wins" />}
                  >
                    <InfoIcon className="size-3.5" />
                  </TooltipTrigger>
                  <TooltipContent className="max-w-72 py-2">{precedence}</TooltipContent>
                </Tooltip>
              </span>
            </th>
          )}
          <th aria-label="Actions" />
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {!rows ? (
          <TableRowsSkeleton
            rows={skeletonRows || 3}
            columns={[
              { bar: "w-40" },
              { bar: "w-14" },
              places && { className: "hidden sm:table-cell", bar: "w-32" },
              { empty: true },
            ]}
          />
        ) : rows.length === 0 ? (
          <tr>
            <td colSpan={places ? 4 : 3} className="h-24 text-center text-muted-foreground">
              {empty}
            </td>
          </tr>
        ) : (
          rows.map((row) => (
            <VariableRow
              key={`${row.name} ${label(row.place)}`}
              row={row}
              label={label}
              places={places}
              showCommand={showCommand}
              onOpen={onOpen}
            />
          ))
        )}
      </tbody>
    </table>
  )
}

function VariableRow({
  row,
  label,
  places,
  showCommand,
  onOpen,
}: {
  row: Row
  label: (place: Place) => string
  places: boolean
  showCommand?: (name: string) => string
  onOpen: (dialog: EnvDialog) => void
}) {
  const [removing, setRemoving] = useState(false)
  const { name, place, replaces = [], readOnly } = row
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
      label: "Change value…",
      icon: PencilSimpleIcon,
      onSelect: () => onOpen({ kind: "change", item: row }),
    },
    !vault &&
      !place.machine && {
        kind: "item" as const,
        label: "Set differently on a machine…",
        icon: DesktopIcon,
        onSelect: () => onOpen({ kind: "add", name, machine: null }),
      },
    {
      kind: "item" as const,
      label: "Copy or move…",
      icon: ArrowsLeftRightIcon,
      onSelect: () => onOpen({ kind: "copy", item: row }),
    },
    command !== undefined && {
      kind: "item" as const,
      label: "Copy command to show it",
      icon: TerminalIcon,
      onSelect: () =>
        void copyText(command).then((done) =>
          done ? toast.success("Command copied", { description: "Run it on a machine that has the variable." }) : toast.error("Couldn’t copy"),
        ),
    },
    !readOnly && { kind: "separator" as const },
    !readOnly && {
      kind: "item" as const,
      label: "Remove…",
      icon: TrashIcon,
      destructive: true,
      onSelect: () => setRemoving(true),
    },
  ].filter((entry) => entry !== false)
  const where = label(place)
  const instead = replaces.length > 0 && `instead of ${replaces.map((other) => lowerFirst(label(other))).join(" and ")}`
  return (
    <RowMenus
      label={`Actions for ${name}, ${lowerFirst(where)}`}
      entries={entries}
      row={(actions) => (
        <tr
          data-variable={name}
          className="transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3"
        >
          <td>
            <div className="flex min-w-0 flex-col items-start">
              <CopyText
                value={name}
                className={row.repeated ? "font-mono text-code text-muted-foreground" : "font-mono text-code font-medium"}
              />
              {places && (
                <span className="max-w-full truncate text-xs text-muted-foreground sm:hidden">
                  {where}
                  {instead && `, ${instead}`}
                </span>
              )}
            </div>
          </td>
          <td>
            <Tooltip>
              <TooltipTrigger
                render={
                  <button
                    type="button"
                    aria-label={readOnly ? `Value of ${name}, hidden` : `Change ${name}, ${lowerFirst(where)}`}
                    className="relative z-10 rounded-sm font-mono text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
                    onClick={() => !readOnly && onOpen({ kind: "change", item: row })}
                  />
                }
              >
                ••••••
              </TooltipTrigger>
              <TooltipContent className="max-w-60 py-2">
                Encrypted, so a saved value can’t be shown here.{!readOnly && " Click to change it."}
              </TooltipContent>
            </Tooltip>
          </td>
          {places && (
            <td className="hidden sm:table-cell">
              <div className="flex min-w-0 flex-col">
                <span className="truncate">{where}</span>
                {instead && <span className="truncate text-xs text-muted-foreground">{instead}</span>}
              </div>
            </td>
          )}
          <td className="text-right">{actions}</td>
        </tr>
      )}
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
