"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { hostOf, patchPreview, patchTunnel, type Preview, type Tunnel } from "@/lib/tunnels"
import { errorToast } from "@/components/error-reference"
import { AudienceChoice, audiences, isGated, useBrowserGated, type Mode } from "@/components/tunnels/free-browser-gate"
import { AudienceRow } from "@/components/tunnels/link-page"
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
import { useShellState } from "@/lib/use-shell-state"

/** Who can open a running preview or tunnel, changed in place; opening it up asks first. */
export function AccessValue({ link }: { link: Preview | Tunnel }) {
  const queryClient = useQueryClient()
  const workspaceGated = useBrowserGated()
  const tunnel = link.kind === "tunnel" ? link : null
  const preview = link.kind === "tunnel" ? null : link
  // The server's own answer for this link; for a private one, whether making it public would be gated.
  const gated = isGated(link) || (link.access_mode !== "public" && !link.owner_team_id && workspaceGated)
  const [confirmPublic, setConfirmPublic] = useShellState("tunnels/access-value.tsx:confirmPublic", false)
  const save = useMutation({
    mutationFn: async (mode: Mode) => {
      if (tunnel) await patchTunnel(tunnel, { access_mode: mode })
      else await patchPreview(link.id, mode)
    },
    onSuccess: async () => {
      const kind = tunnel ? "tunnel" : "preview"
      await queryClient.invalidateQueries({ queryKey: [kind, link.id] })
      await queryClient.invalidateQueries({ queryKey: [`${kind}s`] })
    },
    onError: (error) => errorToast("Couldn’t change who can open it", error),
  })
  // A TCP preview is only ever private; an on-demand one takes its access from its policy.
  const fixed = preview?.target.scheme === "tcp" || preview?.owner_session_kind === "lazy_runtime"
  const name = tunnel?.name ?? "this preview"
  const host = hostOf((tunnel ? tunnel.stable_endpoint : preview?.endpoint) ?? "")
  return (
    <>
      <AudienceRow
        {...audiences(gated)[link.access_mode]}
        choice={
          fixed ? undefined : (
            <AudienceChoice
              name={link.kind}
              value={link.access_mode}
              gated={gated}
              onChange={(mode) => {
                if (mode === "public" && mode !== link.access_mode) setConfirmPublic(true)
                else if (mode !== link.access_mode) save.mutate(mode)
              }}
              disabled={save.isPending}
              upgradeUrl={link.upgrade_url}
              team={Boolean(link.owner_team_id) || link.access_mode === "team"}
            />
          )
        }
      />
      <AlertDialog open={confirmPublic} onOpenChange={setConfirmPublic}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{gated ? `Open ${name} to APIs and webhooks?` : `Make ${name} public?`}</AlertDialogTitle>
            <AlertDialogDescription>
              {gated
                ? `APIs and webhooks reach ${host} without signing in. In a browser, only you and people you add can open it.`
                : `Anyone with ${host} can reach this service without signing in. Only the app’s own login protects it.`}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                setConfirmPublic(false)
                save.mutate("public")
              }}
            >
              {gated ? "Open" : "Make public"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
