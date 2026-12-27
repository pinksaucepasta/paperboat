"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { ApiError, useApiQuery, useMachine } from "@/lib/api"
import { saveViewerPolicy, viewerPolicyQuery, type Tunnel, type ViewerPolicy } from "@/lib/tunnels"
import { savedViewers, viewerListProblem, viewerMutation, viewerSaveMessage } from "@/lib/viewer-access"
import { LoadError } from "@/components/load-error"
import { AccessList, type AccessChange } from "@/components/access-list"
import { Skeleton } from "@/components/ui/skeleton"

/**
 * The people who can open a web tunnel besides its owner: email addresses and *@domain, one list for all its hostnames.
 * `onSaved` runs once the page shows the saved list.
 */
export function ViewerAccess({ tunnel, onSaved }: { tunnel: Tunnel; onSaved: () => void }) {
  const query = useApiQuery(viewerPolicyQuery(tunnel.id))
  // A tunnel that takes no viewer policy (or just ended) answers 404: there is nothing to show.
  if (query.error instanceof ApiError && query.error.status === 404) return null
  if (!query.data) {
    const loading = (
      <div className="flex flex-col gap-3 border-b border-divider py-3">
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
  return <ViewerList tunnel={tunnel} policy={query.data} onSaved={onSaved} />
}

function ViewerList({ tunnel, policy, onSaved }: { tunnel: Tunnel; policy: ViewerPolicy; onSaved: () => void }) {
  const queryClient = useQueryClient()
  // A team's machine brings the team's rules too, also for a tunnel that is not the team's.
  const machine = useMachine(tunnel.created_by_host_id).data
  // A team audience (set outside the console) has no list; adding someone replaces it.
  const teamAudience = policy.configured && policy.audience === "team"
  // The link says who can open it by this list, on its page and in the list of tunnels.
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    return queryClient.invalidateQueries({ queryKey: ["tunnel", tunnel.id] })
  }
  const save = useMutation({
    mutationKey: ["viewers", tunnel.id],
    // One after the other, each made to what the server holds by then.
    scope: { id: `viewers:${tunnel.id}` },
    mutationFn: (change: AccessChange) => {
      const now = queryClient.getQueryData(viewerPolicyQuery(tunnel.id).queryKey) ?? policy
      const list = change(savedViewers(now))
      const problem = viewerListProblem(list)
      if (problem) throw new Error(problem)
      return saveViewerPolicy(tunnel.id, { ...viewerMutation(list), expected_generation: now.generation })
    },
    onSuccess: async () => {
      await refresh()
      toast.success("Saved who can open it")
      onSaved()
    },
    // Someone else saved first: show their list.
    onError: (error) => {
      if (error instanceof ApiError && error.code === "viewer_policy_conflict") return refresh()
    },
  })
  return (
    <div className="flex flex-col gap-3 border-b border-divider py-3" data-viewer-access={tunnel.id}>
      {teamAudience && (
        <p className="text-sm text-muted-foreground">
          A team can open this now. Adding someone replaces it with this list.
        </p>
      )}
      <AccessList
        entries={savedViewers(policy)}
        disabled={false}
        onChange={(change) => save.mutateAsync(change)}
        describe={viewerSaveMessage}
        hint={
          (tunnel.owner_team_id || machine?.owner_team_id) && tunnel.access_mode === "private"
            ? "They sign in with a verified email, and also need the team’s access. Its owner can always open it."
            : "They sign in with a verified email. With nobody listed, only its owner can open it."
        }
      />
    </div>
  )
}
