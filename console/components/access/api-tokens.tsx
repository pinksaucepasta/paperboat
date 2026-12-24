"use client"

import { KeyIcon, PlusIcon } from "@phosphor-icons/react"
import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { meQuery, useApiQuery, useWorkspace } from "@/lib/api"
import { apiTokensQuery, madeBy, notOnServer, PolicyError, revokeApiToken, type APIToken } from "@/lib/policy"
import { queryKeys } from "@/lib/query-keys"
import { accessSummary, permissionLines } from "@/lib/token-scope"
import { useDebounced } from "@/hooks/use-debounced"
import { useNow } from "@/lib/use-now"
import { Time } from "@/components/time"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { ListToolbar, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { LogDrawer } from "@/components/logs/log-table"
import { TableRowsSkeleton } from "@/components/skeletons"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { ListHead, ListTable } from "@/components/list-table"

type State = "active" | "ended"

/** Access → API tokens: credentials for scripts and agents that act as you in this workspace. */
export function ApiTokens() {
  const workspace = useWorkspace()
  const [status, setStatus] = useUrlFilter("status", "")
  const state: State = status === "ended" ? "ended" : "active"
  // The first page of active tokens counts both states; the ended ones are read once they are asked for.
  const [search, setSearch] = useUrlFilter("q", "")
  const q = useDebounced(search.trim(), 200)
  const active = useInfiniteQuery(apiTokensQuery(workspace?.id ?? "", "active", q))
  const ended = useInfiniteQuery(apiTokensQuery(workspace?.id ?? "", "ended", q, state === "ended"))
  const [revoking, setRevoking] = useShellState<APIToken | null>("access/api-tokens.tsx:revoking", null)
  const counts = active.data?.pages[0]
  const create = (
    <Button size="lg" nativeButton={false} render={<Link href="/access/tokens/new" />}>
      <PlusIcon data-icon="inline-start" />
      Create token
    </Button>
  )
  if (active.isError) {
    const missing = active.error instanceof PolicyError && active.error.code === notOnServer
    if (!missing) return <LoadError what="API tokens" error={active.error} retry={() => active.refetch()} />
    return (
      <Empty className="py-16">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <KeyIcon />
          </EmptyMedia>
          <EmptyTitle>API tokens aren’t available on this server yet</EmptyTitle>
        </EmptyHeader>
      </Empty>
    )
  }
  if (workspace && counts && !q && !active.isPlaceholderData && counts.total + counts.ended_total === 0)
    return (
      <Empty className="py-16">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <KeyIcon />
          </EmptyMedia>
          <EmptyTitle>No API tokens yet</EmptyTitle>
          <EmptyDescription>
            A token lets a script or agent act as you in {workspace.name}, limited to what you allow.
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>{create}</EmptyContent>
      </Empty>
    )
  const query = state === "active" ? active : ended
  const tokens = query.data?.pages.flatMap((page) => page.api_tokens) ?? []
  const total = state === "active" ? counts?.total : counts?.ended_total
  return (
    <>
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ value: search, onChange: setSearch, placeholder: "Search tokens" }}
          filters={[
            {
              key: "status",
              label: "Status",
              value: status || undefined,
              options: { ended: "Revoked and expired" },
              onChange: (value) => setStatus(value ?? ""),
            },
          ]}
        >
          {create}
        </ListToolbar>
        {query.isError ? (
          <LoadError what="these tokens" error={query.error} retry={() => query.refetch()} />
        ) : (
          <TokenTable
            tokens={query.isPending ? undefined : tokens}
            state={state}
            searching={q !== ""}
            team={workspace?.kind === "team"}
            onRevoke={setRevoking}
          />
        )}
        {query.hasNextPage && (
          <div className="flex items-center gap-3 text-sm text-muted-foreground">
            <span>
              {tokens.length} of {total} loaded
            </span>
            <Button variant="secondary" onClick={() => query.fetchNextPage()} disabled={query.isFetchingNextPage}>
              {query.isFetchingNextPage ? "Loading…" : "Load more"}
            </Button>
            {query.isFetchNextPageError && <span className="text-destructive">Couldn’t load more. Try again.</span>}
          </div>
        )}
      </div>
      {workspace && revoking && (
        <RevokeToken workspace={workspace.id} token={revoking} onClose={() => setRevoking(null)} />
      )}
    </>
  )
}

const soon = 7 * 86_400_000

function TokenTable({
  tokens,
  state,
  searching,
  team,
  onRevoke,
}: {
  /** Undefined while loading. */
  tokens?: APIToken[]
  state: State
  searching: boolean
  /** A team's owner and admins see every member's tokens, so whose they are matters. */
  team: boolean
  onRevoke: (token: APIToken) => void
}) {
  const now = useNow(60_000)
  const me = useApiQuery(meQuery).data
  const ownerOf = (token: APIToken) => madeBy(token.created_by, token.created_by_name, me?.email)
  const active = state === "active"
  const [open, setOpen] = useState<APIToken>()
  return (
    <>
      <ListTable>
        <colgroup>
          <col />
          <col className="hidden w-[34%] md:table-column" />
          {team && <col className="hidden w-[18%] lg:table-column" />}
          <col className="hidden w-36 sm:table-column" />
          <col className={active ? "w-24 sm:w-32" : "w-44"} />
          {active && <col className="w-22 sm:w-24" />}
        </colgroup>
        <ListHead>
          <th>Name</th>
          <th className="hidden md:table-cell">Access</th>
          {team && <th className="hidden lg:table-cell">Owner</th>}
          <th className="hidden sm:table-cell">Last used</th>
          <th>{active ? "Expires" : "Ended"}</th>
          {active && <th aria-label="Actions" />}
        </ListHead>
        <tbody className="divide-y divide-divider border-b border-divider">
          {!tokens && (
            <TableRowsSkeleton
              rows={3}
              columns={[
                { bar: "w-28" },
                { className: "hidden md:table-cell", bar: "w-48" },
                team && { className: "hidden lg:table-cell", bar: "w-28" },
                { className: "hidden sm:table-cell", bar: "w-20" },
                { bar: "w-20" },
                active && { empty: true },
              ]}
            />
          )}
          {tokens?.map((token) => (
            <tr
              key={token.id}
              data-token={token.name}
              data-log-row={token.id}
              className="relative hover:bg-surface [&>td]:h-14 [&>td]:px-3 [&>td]:py-2"
            >
              <td>
                {/* The whole row opens the details; Revoke sits above this button. */}
                <button
                  type="button"
                  className="block w-full truncate text-left font-medium after:absolute after:inset-0"
                  title={token.name}
                  onClick={() => setOpen(token)}
                >
                  {token.name}
                </button>
                {/* On a narrow screen one line under the name says what the hidden columns would. */}
                <span className="block truncate text-xs text-muted-foreground lg:hidden">
                  <span className="md:hidden">{accessSummary(token)}</span>
                  {team && <span className="hidden md:inline">{ownerOf(token)}</span>}
                </span>
              </td>
              <td className="hidden truncate md:table-cell">{accessSummary(token)}</td>
              {team && <td className="hidden truncate text-muted-foreground lg:table-cell">{ownerOf(token)}</td>}
              <td className="hidden text-muted-foreground sm:table-cell">
                {token.last_used_at ? <Time iso={token.last_used_at} relative /> : "Never"}
              </td>
              <td className="whitespace-nowrap text-muted-foreground">
                {token.revoked_at ? (
                  <>
                    Revoked <Time iso={token.revoked_at} relative />
                  </>
                ) : active ? (
                  <span className={now > 0 && Date.parse(token.expires_at) - now < soon ? "text-warning" : undefined}>
                    <Time iso={token.expires_at} relative />
                  </span>
                ) : (
                  <>
                    Expired <Time iso={token.expires_at} relative />
                  </>
                )}
              </td>
              {active && (
                <td className="text-right">
                  <Button
                    className="relative z-10"
                    variant="outline"
                    onClick={() => onRevoke(token)}
                    aria-label={`Revoke ${token.name}`}
                  >
                    Revoke
                  </Button>
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </ListTable>
      {tokens?.length === 0 && (
        <p className="py-12 text-center text-sm text-muted-foreground">
          {searching ? "No tokens match" : active ? "No active tokens" : "No revoked or expired tokens"}
        </p>
      )}
      {open && (
        <LogDrawer
          open
          onOpenChange={(next) => !next && setOpen(undefined)}
          rowId={open.id}
          title={open.name}
          fields={[
            ["Access", accessSummary(open)],
            ["Owner", team && ownerOf(open)],
            ["Last used", open.last_used_at ? <Time key="used" iso={open.last_used_at} relative /> : "Never"],
            [
              open.revoked_at ? "Revoked" : active ? "Expires" : "Expired",
              <Time key="end" iso={open.revoked_at ?? open.expires_at} relative />,
            ],
          ]}
        >
          <Permissions label="Areas" lines={permissionLines(open).areas} />
          <Permissions label="On machines" lines={permissionLines(open).onMachines} />
        </LogDrawer>
      )}
    </>
  )
}

function Permissions({ label, lines }: { label: string; lines: [name: string, value: string][] }) {
  if (lines.length === 0) return null
  return (
    <section className="w-full not-first:mt-4" data-token-permissions>
      <h3 className="pb-1.5 font-medium">{label}</h3>
      <ul className="border-t border-divider">
        {lines.map(([name, value]) => (
          <li key={name} className="flex justify-between gap-6 border-b border-divider py-1.5">
            <span className="shrink-0">{name}</span>
            <span className="min-w-0 text-right break-words text-muted-foreground">{value}</span>
          </li>
        ))}
      </ul>
    </section>
  )
}

function RevokeToken({ workspace, token, onClose }: { workspace: string; token: APIToken; onClose: () => void }) {
  const queryClient = useQueryClient()
  const revoke = useMutation({
    mutationFn: () => revokeApiToken(workspace, token.id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.apiTokens(workspace) })
      onClose()
    },
  })
  return (
    <AlertDialog open onOpenChange={(open) => !open && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Revoke {token.name}?</AlertDialogTitle>
        </AlertDialogHeader>
        <p className="text-sm text-muted-foreground">Scripts and agents using it stop working at once.</p>
        {revoke.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={revoke.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={revoke.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={revoke.isPending}
            onClick={(event) => {
              event.preventDefault()
              revoke.mutate()
            }}
          >
            {revoke.isPending ? "Revoking…" : "Revoke token"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
