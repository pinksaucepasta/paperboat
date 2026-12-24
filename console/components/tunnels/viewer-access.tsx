"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { ApiError, useApiQuery, useMachine } from "@/lib/api"
import { saveViewerPolicy, viewerPolicyQuery, type Tunnel, type ViewerPolicy } from "@/lib/tunnels"
import { savedViewers, viewerListProblem, viewerMutation, viewerSaveMessage } from "@/lib/viewer-access"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { AccessList } from "@/components/access-list"
import { Button } from "@/components/button"
import { FieldError } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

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
  // A saved policy remounts the form, so its draft starts from what the server holds.
  return <ViewerForm key={query.data.generation} tunnel={tunnel} policy={query.data} onSaved={onSaved} />
}

function ViewerForm({ tunnel, policy, onSaved }: { tunnel: Tunnel; policy: ViewerPolicy; onSaved: () => void }) {
  const queryClient = useQueryClient()
  // A team's machine brings the team's rules too, also for a tunnel that is not the team's.
  const machine = useMachine(tunnel.created_by_host_id).data
  const saved = savedViewers(policy)
  const [draft, setDraft] = useShellState<string[]>(`tunnels/viewer-access.tsx:${tunnel.id}:draft`, saved)
  // A team audience (set outside the console) has no list; saving replaces it.
  const teamAudience = policy.configured && policy.audience === "team"
  const dirty = teamAudience || JSON.stringify(draft) !== JSON.stringify(saved)
  const problem = viewerListProblem(draft)
  // The link says who can open it by this list, on its page and in the list of tunnels.
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    return queryClient.invalidateQueries({ queryKey: ["tunnel", tunnel.id] })
  }
  const save = useMutation({
    mutationKey: ["viewers", tunnel.id],
    mutationFn: (mutation: Parameters<typeof saveViewerPolicy>[1]) => saveViewerPolicy(tunnel.id, mutation),
    onSuccess: async () => {
      await refresh()
      toast.success("Saved who can open it")
      onSaved()
    },
    // Someone else saved first: show their list.
    onError: (error) => {
      if (error instanceof ApiError && error.code === "viewer_policy_conflict") void refresh()
    },
  })
  return (
    <div className="flex flex-col gap-3 border-b border-divider py-3" data-viewer-access={tunnel.id}>
      {teamAudience && (
        <p className="text-sm text-muted-foreground">A team can open this now. Saving replaces it with this list.</p>
      )}
      <AccessList
        entries={draft}
        disabled={save.isPending}
        onChange={setDraft}
        hint={
          (tunnel.owner_team_id || machine?.owner_team_id) && tunnel.access_mode === "private"
            ? "They sign in with a verified email, and also need the team’s access. Its owner can always open it."
            : "They sign in with a verified email. With nobody listed, only its owner can open it."
        }
      />
      {problem && <FieldError>{problem}</FieldError>}
      {save.isError && (
        <FieldError>
          <ErrorMessage error={save.error} message={viewerSaveMessage(save.error) ?? undefined} />
        </FieldError>
      )}
      {dirty && (
        <Button
          size="lg"
          className="self-start"
          disabled={Boolean(problem) || save.isPending}
          onClick={() => save.mutate({ ...viewerMutation(draft), expected_generation: policy.generation })}
        >
          {save.isPending ? "Saving…" : "Save"}
        </Button>
      )}
    </div>
  )
}
