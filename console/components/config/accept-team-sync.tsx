"use client"

import { useQueryClient } from "@tanstack/react-query"
import { answerTeamSyncRequest, replacesText, type ConfigTeamSyncRequest } from "@/lib/config-sync"
import { ConfirmAction } from "@/components/list-toolbar"

/** Accepting a team's request while something else syncs on the machine: says what it replaces first. */
export function AcceptTeamSync({
  request,
  onClose,
}: {
  request: ConfigTeamSyncRequest & { replaces: NonNullable<ConfigTeamSyncRequest["replaces"]> }
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open
      onOpenChange={(open) => !open && onClose()}
      title={`Sync ${request.machine_name} from ${request.team_name}?`}
      description={replacesText(request.machine_name, request.replaces, {
        name: request.repository_name,
        branch: request.branch,
      })}
      action="Accept"
      pending="Accepting…"
      mutation={{
        mutationFn: () => answerTeamSyncRequest(request, true),
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ["config-sync"] }),
      }}
    />
  )
}

/** Whether accepting needs that question. */
export const replacesSync = (
  request: ConfigTeamSyncRequest,
): request is Parameters<typeof AcceptTeamSync>[0]["request"] => Boolean(request.replaces)
