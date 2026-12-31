"use client"

import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import { meQuery, useApiQuery } from "@/lib/api"
import { hostOf, patchTunnel, type Tunnel } from "@/lib/tunnels"
import { errorToast } from "@/components/error-reference"
import {
  AudienceChoice,
  audienceWords,
  choicesOf,
  isGated,
  linkAudience,
  madeBy,
  modeFor,
  useBrowserGated,
  whoOpens,
  type Audience,
} from "@/components/tunnels/free-browser-gate"
import { AudienceRow } from "@/components/tunnels/link-page"
import { ViewerAccess } from "@/components/tunnels/viewer-access"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { useShellState } from "@/lib/use-shell-state"

/** What changing to it would do, where that deserves a yes: letting more in, or dropping the people listed. */
function warning(
  to: Audience,
  link: Tunnel,
  theirs?: boolean,
): { title: string; text: string; action: string } | undefined {
  const { name } = link
  const host = hostOf(link.stable_endpoint)
  if (to === "anyone")
    return {
      title: `Open ${name} to anyone?`,
      text: `Anyone with ${host} can reach it without signing in. Only the app’s own login protects it.`,
      action: "Open to anyone",
    }
  if ((to === "me" || to === "team") && link.allowed_viewers)
    return {
      title: to === "team" ? "Only your team?" : theirs ? "Only its owner?" : "Only you?",
      text: `The people you added to ${name} lose access, and the list is emptied.`,
      action: audienceWords(to, theirs).label,
    }
}

/** Who can open a running tunnel, changed in place; the one list of people shows only while it is people who can. */
export function AccessValue({ link }: { link: Tunnel }) {
  const queryClient = useQueryClient()
  const workspaceGated = useBrowserGated()
  const me = useApiQuery(meQuery).data
  const theirs = me !== undefined && me.id !== madeBy(link)
  // The server's own answer for this link; for a private one, whether making it public would be gated.
  const gated = isGated(link) || (link.access_mode !== "public" && !link.owner_team_id && workspaceGated)
  const [asked, setAsked] = useShellState<Audience | undefined>("tunnels/access-value.tsx:asked", undefined)
  // Chosen, but nobody listed yet: the list below is where the people go.
  const [inviting, setInviting] = useShellState("tunnels/access-value.tsx:inviting", false)
  const current = linkAudience(link)
  const choices = choicesOf(link)
  // Who may change only the list limits a public tunnel by saving one: its access mode stays.
  const audience = inviting && (current === "me" || (current === "anyone" && !choices.me)) ? "people" : current
  const save = useMutation({
    // One change on the server: it sets who can open the link and ends the access of the people listed before.
    mutationFn: (to: Audience) => patchTunnel(link, { access_mode: modeFor[to] }),
    // The list of people opens only once the link is closed to others: until then it says who can really open it.
    onSuccess: (_, to) => setInviting(to === "people"),
    onSettled: async () => {
      await queryClient.invalidateQueries({ queryKey: ["tunnel", link.id] })
      await queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    },
    onError: (error) => errorToast("Couldn’t change who can open it", error),
  })
  // While the list below is being saved, `link` is not yet what the server has: a choice made now would be lost.
  const listSaving = useIsMutating({ mutationKey: ["viewers", link.id] }) > 0
  const choose = (to: Audience) => {
    if (to === audience) return
    if (to === "people" && (link.access_mode === "private" || !choices.me)) return setInviting(true)
    if (to === "me" && current === "me" && link.access_mode === "private") return setInviting(false)
    if (warning(to, link, theirs)) setAsked(to)
    else save.mutate(to)
  }
  // The edge cannot ask who connects to a TCP or UDP port; an on-demand tunnel takes its access from its policy.
  const scheme = link.target?.scheme
  // Without choices the server takes no change from this reader.
  const fixed =
    scheme === "tcp" ||
    scheme === "udp" ||
    link.lease?.owner_session_kind === "lazy_runtime" ||
    !link.access_choices?.length
  const ask = asked && warning(asked, link, theirs)
  return (
    <>
      <AudienceRow
        {...(audience === current ? whoOpens(link, theirs) : audienceWords(audience, theirs))}
        {...(save.isPending && { detail: "Saving…" })}
        choice={
          fixed ? undefined : (
            <AudienceChoice
              name="tunnel"
              value={audience}
              label={audience === current ? whoOpens(link, theirs).label : undefined}
              gated={gated}
              onChange={choose}
              disabled={save.isPending || listSaving}
              theirs={theirs}
              upgradeUrl={link.upgrade_url}
              {...choices}
              people={choices.people && (link.access_mode !== "team" || choices.me)}
            />
          )
        }
      />
      {audience === "people" && choices.people && <ViewerAccess tunnel={link} onSaved={() => setInviting(false)} />}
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
