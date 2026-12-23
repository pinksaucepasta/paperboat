"use client"

import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import {
  hostOf,
  patchPreview,
  patchTunnel,
  routesQuery,
  saveViewerPolicy,
  viewerPolicyQuery,
  type Preview,
  type Tunnel,
} from "@/lib/tunnels"
import { errorToast } from "@/components/error-reference"
import {
  AudienceChoice,
  audiences,
  isGated,
  linkAudience,
  modeFor,
  useBrowserGated,
  whoOpens,
  type Audience,
} from "@/components/tunnels/free-browser-gate"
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

/** The people one list lets in, set for every web route of the link: nobody but its owner, or everybody. */
async function setLists(queryClient: QueryClient, link: Preview | Tunnel, audience: "owner" | "public") {
  const kind = link.kind === "tunnel" ? ("tunnel" as const) : ("preview" as const)
  const routes =
    link.kind === "tunnel"
      ? (await queryClient.fetchQuery(routesQuery(link.id))).filter((route) => route.protocol === "http").map((route) => route.id)
      : [link.route_id].filter((id) => id !== undefined)
  for (const routeId of routes) {
    const target = { kind, id: link.id, routeId }
    const policy = await queryClient.fetchQuery({ ...viewerPolicyQuery(target), staleTime: 0 })
    if (policy.configured && policy.audience !== audience)
      await saveViewerPolicy(target, { audience, expected_generation: policy.generation })
  }
}

/** What changing to it would do, where that deserves a yes: letting more in, or dropping the people listed. */
function warning(to: Audience, link: Preview | Tunnel): { title: string; text: string; action: string } | undefined {
  const name = link.kind === "tunnel" ? link.name : "this tunnel"
  const host = hostOf((link.kind === "tunnel" ? link.stable_endpoint : link.endpoint) ?? "")
  if (to === "anyone")
    return {
      title: `Open ${name} to anyone?`,
      text: `Anyone with ${host} can reach it without signing in. Only the app’s own login protects it.`,
      action: "Open to anyone",
    }
  if (to === "me" && link.allowed_viewers)
    return {
      title: "Only you?",
      text: `The people you added to ${name} lose access, and the list is emptied.`,
      action: "Only me",
    }
}

/** Who can open a running tunnel, changed in place. */
export function AccessValue({ link }: { link: Preview | Tunnel }) {
  const queryClient = useQueryClient()
  const workspaceGated = useBrowserGated()
  const kind = link.kind === "tunnel" ? "tunnel" : "preview"
  // The server's own answer for this link; for a private one, whether making it public would be gated.
  const gated = isGated(link) || (link.access_mode !== "public" && !link.owner_team_id && workspaceGated)
  const [asked, setAsked] = useShellState<Audience | undefined>("tunnels/access-value.tsx:asked", undefined)
  // Chosen, but nobody listed yet: the list below is where the people go.
  const [inviting, setInviting] = useShellState("tunnels/access-value.tsx:inviting", false)
  const current = linkAudience(link)
  const audience = current === "me" && inviting ? "people" : current
  const save = useMutation({
    mutationFn: async (to: Audience) => {
      const access_mode = modeFor[to]
      // Closing starts with the list and opening ends with it: cut off halfway, the link lets in too few, never too many.
      if (to === "me") await setLists(queryClient, link, "owner")
      if (access_mode !== link.access_mode)
        await (link.kind === "tunnel" ? patchTunnel(link, { access_mode }) : patchPreview(link.id, access_mode))
      if (to === "anyone") await setLists(queryClient, link, "public")
    },
    // The list of people opens only once the link is closed to others: until then it says who can really open it.
    onSuccess: (_, to) => setInviting(to === "people"),
    // Also after an error: the mode may have changed before the list was refused.
    onSettled: async () => {
      await queryClient.invalidateQueries({ queryKey: [kind, link.id] })
      await queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    },
    onError: (error) => errorToast("Couldn’t change who can open it", error),
  })
  const choose = (to: Audience) => {
    if (to === audience) return
    if (to === "people" && link.access_mode === "private") return setInviting(true)
    if (to === "me" && current === "me" && link.access_mode === "private") return setInviting(false)
    if (warning(to, link)) setAsked(to)
    else save.mutate(to)
  }
  // The edge cannot ask who connects to a TCP or UDP port; an on-demand tunnel takes its access from its policy.
  const scheme = link.target?.scheme
  const fixed = scheme === "tcp" || scheme === "udp" || (link.kind !== "tunnel" && link.owner_session_kind === "lazy_runtime")
  const ask = asked && warning(asked, link)
  return (
    <>
      <AudienceRow
        {...(audience === current ? whoOpens(link) : audiences[audience])}
        {...(save.isPending && { detail: "Saving…" })}
        choice={
          fixed ? undefined : (
            <AudienceChoice
              name={kind}
              value={audience}
              gated={gated}
              onChange={choose}
              disabled={save.isPending}
              upgradeUrl={link.upgrade_url}
              team={Boolean(link.owner_team_id)}
            />
          )
        }
      />
      <AlertDialog open={Boolean(ask)} onOpenChange={(open) => !open && setAsked(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{ask?.title}</AlertDialogTitle>
            <AlertDialogDescription>{ask?.text}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                setAsked(undefined)
                save.mutate(asked!)
              }}
            >
              {ask?.action}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
