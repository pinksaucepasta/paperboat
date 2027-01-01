"use client"

import { KeyIcon, PlusIcon } from "@phosphor-icons/react"
import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { meQuery, useApiQuery, useWorkspace } from "@/lib/api"
import {
  approveApiToken,
  apiTokensQuery,
  madeBy,
  notOnServer,
  PolicyError,
  revokeApiToken,
  type APIToken,
} from "@/lib/policy"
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
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { ListToolbar, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { LogDrawer } from "@/components/logs/log-table"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { Table } from "@/components/data-table"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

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
  const team = useCount("team", workspace && Number(workspace.kind === "team")) === 1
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
  const none = (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <KeyIcon />
        </EmptyMedia>
        <EmptyTitle>No API tokens yet</EmptyTitle>
        <EmptyDescription>
          A token lets a script or agent act as you in {workspace?.name ?? "this workspace"}, limited to what you allow.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>{create}</EmptyContent>
    </Empty>
  )
  const query = state === "active" ? active : ended
  const tokens = query.data?.pages.flatMap((page) => page.items) ?? []
  const total = state === "active" ? counts?.total : counts?.ended_total
  return (
    <>
      <ListOrEmpty
        isEmpty={q || active.isPlaceholderData ? false : counts && counts.total + counts.ended_total === 0}
        empty={none}
      >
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
              team={team}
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
      </ListOrEmpty>
      {workspace && revoking && (
        <RevokeToken workspace={workspace.id} token={revoking} onClose={() => setRevoking(null)} />
      )}
    </>
  )
}

const actions = "relative z-10 inline-flex gap-2 max-xl:flex-col"
const soon = 7 * 86_400_000
/** Its team requires the company sign-in, and its person has not approved it after one. */
export const needsApproval = (mine: boolean) => (mine ? "Needs approval" : "Needs its owner’s approval")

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
  const queryClient = useQueryClient()
  const workspace = useWorkspace()?.id ?? ""
  const approve = useMutation({
    mutationFn: (token: APIToken) => approveApiToken(workspace, token.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.apiTokens(workspace) }),
    onError: (error) => errorToast("Couldn’t approve the token", error),
  })
  const waits = (token: APIToken) => active && token.needs_approval
  // Which tokens wait and which of those are one's own, two bits each, and whether the team's owners stand beside them.
  const waiting = useCount(
    "waiting",
    tokens?.slice(0, 26).reduce((sum, token, row) => sum + (waits(token) ? (token.mine ? 3 : 1) : 0) * 4 ** row, 0),
  )
  const waited = (row: number) => Math.floor(waiting / 4 ** row) % 4
  const approving = tokens
    ? tokens.some((token) => waits(token) && token.mine)
    : Array.from({ length: 26 }, (_, row) => row).some((row) => waited(row) === 3)
  return (
    <>
      <Table
        lastLine
        items={tokens}
        rowKey={(token) => token.id}
        rowProps={(token) => ({ "data-token": token.name, "data-log-row": token.id })}
        placeholders={3}
        columns={[
          {
            header: "Name",
            cellClassName: "py-2",
            loading: (row) => (
              <>
                <TextSkeleton className="w-28" />
                {waited(row) > 0 && <TextSkeleton line="text-xs" className="w-24" />}
                <TextSkeleton line={team ? "text-xs lg:hidden" : "text-xs md:hidden"} className="w-32" />
              </>
            ),
            cell: (token) => (
              <>
                {/* The whole row opens the details; Revoke sits above this button. */}
                <button
                  type="button"
                  className="block w-full truncate text-left font-medium after:absolute after:inset-0"
                  title={token.name}
                  onClick={() => setOpen(token)}
                >
                  {token.name}
                </button>
                {waits(token) && (
                  <span className="block truncate text-xs text-warning">{needsApproval(token.mine)}</span>
                )}
                {/* On a narrow screen one line under the name says what the hidden columns would. */}
                <span className="block truncate text-xs text-muted-foreground lg:hidden">
                  <span className="md:hidden">{accessSummary(token)}</span>
                  {team && <span className="hidden md:inline">{ownerOf(token)}</span>}
                </span>
              </>
            ),
          },
          {
            header: "Access",
            className: approving ? "hidden w-[22%] md:table-cell" : "hidden w-[34%] md:table-cell",
            cellClassName: "text-foreground",
            bar: "w-48",
            cell: accessSummary,
          },
          team && { header: "Owner", className: "hidden w-[18%] lg:table-cell", bar: "w-28", cell: ownerOf },
          {
            header: "Last used",
            className: "hidden w-36 sm:table-cell xl:w-[15%]",
            bar: "w-20",
            cell: (token) => (token.last_used_at ? <Time iso={token.last_used_at} relative /> : "Never"),
          },
          {
            header: active ? "Expires" : "Ended",
            className: active ? "w-24 sm:w-32 xl:w-[13%]" : "w-44 xl:w-[18%]",
            cellClassName: "whitespace-nowrap",
            bar: "w-20",
            cell: (token) =>
              token.revoked_at ? (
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
              ),
          },
          active && {
            header: "Actions",
            head: null,
            className: approving ? "w-26 text-right xl:w-44" : "w-22 text-right sm:w-24",
            cellClassName: approving ? "py-2 whitespace-nowrap text-foreground" : "whitespace-nowrap text-foreground",
            loading: (row) => (
              <span className={actions}>
                {waited(row) === 3 && (
                  <Button variant="outline" disabled>
                    Approve
                  </Button>
                )}
                <Button variant="outline" disabled>
                  Revoke
                </Button>
              </span>
            ),
            cell: (token) => (
              <span className={actions}>
                {waits(token) && token.mine && (
                  <Button
                    variant="outline"
                    disabled={approve.isPending}
                    onClick={() => approve.mutate(token)}
                    aria-label={`Approve ${token.name}`}
                  >
                    Approve
                  </Button>
                )}
                <Button variant="outline" onClick={() => onRevoke(token)} aria-label={`Revoke ${token.name}`}>
                  Revoke
                </Button>
              </span>
            ),
          },
        ]}
      />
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
            <span className="min-w-0 truncate text-right text-muted-foreground" title={value}>
              {value}
            </span>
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
