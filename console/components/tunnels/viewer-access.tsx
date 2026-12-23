"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  hostOf,
  routesQuery,
  saveViewerPolicy,
  viewerPolicyQuery,
  type Tunnel,
  type ViewerPolicy,
  type ViewerTarget,
} from "@/lib/tunnels"
import {
  isLimitedPublicRoute,
  savedViewers,
  viewerListProblem,
  viewerMutation,
  viewerSaveMessage,
} from "@/lib/viewer-access"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { AccessList } from "@/components/access-list"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { FieldError } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"
import { isGated } from "@/components/tunnels/free-browser-gate"

/** The people each HTTP route of a private or public tunnel lets in; rows of the page's "Who can open it" section. */
export function TunnelViewers({ tunnel }: { tunnel: Tunnel }) {
  const routes = useApiQuery(routesQuery(tunnel.id))
  if (tunnel.access_mode !== "private" && tunnel.access_mode !== "public") return null
  if (routes.isError)
    return <LoadError what="the people you added" error={routes.error} retry={() => routes.refetch()} />
  const web = (routes.data ?? []).filter((route) => route.protocol === "http" && route.desired_state === "active")
  return web.map((route) => (
    <ViewerAccess
      key={route.id}
      target={{ kind: "tunnel", id: tunnel.id, routeId: route.id }}
      title={web.length > 1 ? `People I choose for ${route.host_match.hostname ?? hostOf(tunnel.stable_endpoint)}${route.path_prefix ?? ""}` : undefined}
      teamOwned={Boolean(tunnel.owner_team_id)}
      publicResource={tunnel.access_mode === "public"}
      gated={isGated(tunnel)}
    />
  ))
}

/**
 * Who can open a preview or an HTTP tunnel route besides its owner: email addresses and *@domain. A public one stays
 * open to anyone until a list is saved, and can be opened to anyone again.
 */
export function ViewerAccess({
  target,
  title = "People I choose",
  teamOwned,
  publicResource = false,
  gated = false,
}: {
  target: ViewerTarget
  title?: string
  teamOwned: boolean
  publicResource?: boolean
  /** Free plan: browser page loads sign in first, and a fully public audience is refused (browser_public_needs_pro). */
  gated?: boolean
}) {
  const query = useApiQuery(viewerPolicyQuery(target))
  // A preview that takes no viewer policy (or just ended) answers 404: there is nothing to show.
  if (query.error instanceof ApiError && query.error.status === 404) return null
  if (!query.data) {
    const loading = (
      <div className="flex flex-col gap-3 border-b border-divider py-3">
        <div className="flex min-h-8 items-center">
          <h3 className="text-sm">{title}</h3>
        </div>
        <Skeleton className="h-9 w-full" />
        <Skeleton className="h-3 w-72 max-w-full max-sm:h-7" />
      </div>
    )
    return query.isError ? (
      <LoadError what="the people you added" error={query.error} retry={() => query.refetch()} instead={loading} />
    ) : (
      loading
    )
  }
  // A saved policy remounts the form, so its draft starts from what the server holds.
  return (
    <ViewerForm
      key={query.data.generation}
      target={target}
      title={title}
      teamOwned={teamOwned}
      publicResource={publicResource}
      gated={gated}
      policy={query.data}
    />
  )
}

function ViewerForm({
  target,
  title,
  teamOwned,
  publicResource,
  gated,
  policy,
}: {
  target: ViewerTarget
  title: string
  teamOwned: boolean
  publicResource: boolean
  gated: boolean
  policy: ViewerPolicy
}) {
  const queryClient = useQueryClient()
  const key = `tunnels/viewer-access.tsx:${target.kind}:${target.id}:${target.routeId}`
  const saved = savedViewers(policy)
  const limited = publicResource && isLimitedPublicRoute(policy)
  // An untouched empty list on an open route is not a change, so Save never limits it to the owner by itself.
  const open = publicResource && !limited
  const [draft, setDraft] = useShellState<string[]>(`${key}:draft`, saved)
  const [confirmOpen, setConfirmOpen] = useShellState(`${key}:open`, false)
  // A team audience (set outside the console) has no list; saving replaces it.
  const teamAudience = policy.configured && policy.audience === "team"
  const dirty = teamAudience || JSON.stringify(draft) !== JSON.stringify(saved)
  // A running public preview takes a list or everyone, never its owner alone (server ensurePolicyEdgeMode).
  const needsSomeone = target.kind === "preview" && publicResource && !gated && dirty && draft.length === 0
  const problem = needsSomeone ? "Add someone, or open it to anyone." : viewerListProblem(draft)
  // The link says who can open it by this list, on its page and in the list of tunnels.
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    return queryClient.invalidateQueries({ queryKey: [target.kind, target.id] })
  }
  const save = useMutation({
    mutationFn: (mutation: Parameters<typeof saveViewerPolicy>[1]) => saveViewerPolicy(target, mutation),
    onSuccess: async () => {
      await refresh()
      toast.success("Saved who can open it")
    },
    // Someone else saved first: show their list.
    onError: (error) => {
      if (error instanceof ApiError && error.code === "viewer_policy_conflict") void refresh()
    },
  })
  return (
    <div className="flex flex-col gap-3 border-b border-divider py-3" data-viewer-access={target.routeId}>
      <div className="flex min-h-8 items-center justify-between gap-3">
        <h3 className="text-sm">{title}</h3>
        {dirty && (
          <Button
            size="lg"
            disabled={Boolean(problem) || save.isPending}
            onClick={() => save.mutate({ ...viewerMutation(draft), expected_generation: policy.generation })}
          >
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        )}
      </div>
        {limited && (
          <div className="flex flex-wrap items-center gap-3 text-sm">
            <p className="min-w-0 flex-1 text-muted-foreground">
              Only you and the people listed here can open it in a browser. APIs and webhooks pass.
            </p>
            {!gated && (
              <Button variant="secondary" onClick={() => setConfirmOpen(true)} disabled={save.isPending}>
                Open to anyone
              </Button>
            )}
          </div>
        )}
        {teamAudience && (
          <p className="text-sm text-muted-foreground">A team can open this now. Saving replaces it with this list.</p>
        )}
        <AccessList
          entries={draft}
          disabled={save.isPending}
          onChange={setDraft}
          hint={
            open && gated
              ? "Add people to let them open it in a browser too. APIs and webhooks pass without signing in."
              : open
              ? "Add people so only you and they can open it in a browser. APIs and webhooks keep passing."
              : teamOwned && !publicResource
                ? "They sign in with a verified email, and also need the team’s access. You can always open it."
                : publicResource
                  ? "They sign in with a verified email."
                  : "They sign in with a verified email. With nobody listed, only you can open it."
          }
        />
        {problem && <FieldError>{problem}</FieldError>}
        {save.isError && (
          <FieldError>
            <ErrorMessage error={save.error} message={viewerSaveMessage(save.error) ?? undefined} />
          </FieldError>
        )}
      <AlertDialog open={confirmOpen} onOpenChange={setConfirmOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Open this tunnel to anyone?</AlertDialogTitle>
            <AlertDialogDescription>
              Anyone with the link can reach this service without signing in. Only the app’s own login protects it.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => save.mutate({ audience: "public", expected_generation: policy.generation })}
            >
              Open to anyone
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}
