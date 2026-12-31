"use client"

import Link from "next/link"
import { useWorkspace } from "@/lib/api"
import { useBilling } from "@/lib/billing"
import type { Tunnel } from "@/lib/tunnels"
import { Choice, ChoiceText } from "@/components/choice"
import { DropdownMenuItem } from "@/components/dropdown-menu"

/*
 * Who can open a tunnel. The server keeps an access mode and, for a browser, a list of people; the console offers the
 * four answers they add up to:
 *   private, or public with its people limited  only me, or the people I choose where somebody is listed
 *   public                                      anyone
 *   team                                        set from pb or by the workspace's policy
 * People are limited on the Free plan's public link on a Paperboat edge (server browseraccess, applyNavigationGate) and on a
 * public one with a list.
 */

export type Mode = "public" | "private" | "team"
export type Audience = "me" | "people" | "anyone" | "team"

export const audiences: Record<Audience, { label: string; detail?: string }> = {
  me: { label: "Only me" },
  people: { label: "People I choose", detail: "They sign in." },
  anyone: { label: "Anyone with the link", detail: "Nobody signs in." },
  team: { label: "My team", detail: "Members sign in." },
}

/** A private link that a team governs and nobody was listed on: its access rules let teammates in (`open_to_access_rules`). */
const openToRules = { label: "Its owner, and whoever an access rule allows" }

/** Nobody signs in to a TCP or UDP address. A private TCP tunnel, made with pb, has none: only its owner's machines reach it. */
const portAudiences = {
  public: { label: "Anyone with the address", detail: "Nobody signs in." },
  private: { label: "Only me", detail: "From my machines, with pb." },
}

/** The access mode each answer asks the server for. */
export const modeFor: Record<Audience, Mode> = { me: "private", people: "private", anyone: "public", team: "team" }

/** What a workspace's default access mode means for a new link. */
export const audienceOf = (mode: Mode, gated: boolean): Audience =>
  mode === "team" ? "team" : mode === "private" || gated ? "me" : "anyone"

/** A resource the server marked signin_required_free (effective_access on read and list). */
export const isGated = (resource: { effective_access?: string }) => resource.effective_access === "signin_required_free"

/** Its first service is a TCP or UDP port. */
export const isPort = (link: Tunnel) => link.target?.scheme === "tcp" || link.target?.scheme === "udp"

/** Who can open a link now. `allowed_viewers` is how many people its lists let in; without a list it is absent. */
export const linkAudience = (link: Tunnel): Audience => {
  if (isPort(link)) return link.access_mode === "public" ? "anyone" : "me"
  if (link.access_mode === "team") return "team"
  if (link.access_mode === "public" && !isGated(link) && link.allowed_viewers === undefined) return "anyone"
  return link.allowed_viewers ? "people" : "me"
}

/** Whose tunnel it is: a team's tunnel names who made it, a person or the machine. */
export const madeBy = (link: Tunnel) => (link.owner_team_id ? link.created_by_actor_id : link.account_id)

/** The same in words, for the list and the link's page. `theirs`: another person made it, so "only me" is not the reader. */
export function whoOpens(link: Tunnel, theirs?: boolean): { label: string; detail?: string } {
  // Rules first: a tunnel whose first service is a port can have a hostname too.
  if (link.open_to_access_rules) return openToRules
  if (isPort(link)) return portAudiences[link.access_mode === "public" ? "public" : "private"]
  return audienceWords(linkAudience(link), theirs)
}

/** One answer's words, for the person who made the tunnel or for somebody else who manages it. */
export const audienceWords = (audience: Audience, theirs?: boolean) =>
  audience === "me" && theirs ? { label: "Only its owner" } : audiences[audience]

/** Who can open a link that has just been made, said plainly. */
export const whoCanOpen = (link: Tunnel) =>
  link.open_to_access_rules
    ? "Its owner can open it, and whoever an access rule allows."
    : {
        me: "Only you can open it, until you add people on its page.",
        people: "Only you and the people you added can open it.",
        anyone: "Anyone with the link can open it.",
        team: "Team members you give access can open it.",
      }[linkAudience(link)]

/** True when the selected workspace's plan gates browser page loads (billing browser_sign_in_required). */
export function useBrowserGated(): boolean {
  const workspace = useWorkspace()
  const billing = useBilling(workspace)
  return billing.data?.browser_sign_in_required === true
}

/** The answers to offer: `closed`, never anyone, `me` false, not closing it, `people` false, no list, and `team`, also the team. The one it has is always among them. */
export const offeredAudiences = ({
  value,
  gated,
  closed,
  me = true,
  people = true,
  team = false,
}: {
  value: Audience
  gated: boolean
  closed?: boolean
  me?: boolean
  people?: boolean
  team?: boolean
}) => {
  const offered: Record<Audience, boolean> = { me, people, anyone: !gated && !closed, team }
  return (["me", "people", "anyone", "team"] as const).filter((each) => each === value || offered[each])
}

/** What a tunnel's page offers, by what the server takes from this reader. */
export const choicesOf = ({ access_choices: modes = [] }: Pick<Tunnel, "access_choices">) => ({
  closed: !modes.includes("public"),
  me: modes.includes("private"),
  people: modes.includes("people"),
  team: modes.includes("team"),
})

/** Who can open it, as a choice: the menu compares the options, and names what Pro adds where the plan lacks it. */
export function AudienceChoice({
  name,
  value,
  label,
  gated,
  closed,
  onChange,
  disabled,
  upgradeUrl,
  me,
  people,
  team,
  theirs,
  field,
  upgradeDetail = "In Pro, or on your own edge.",
}: {
  /** Names this menu among those on a page: an open menu survives the static shell → server page swap. */
  name: string
  value: Audience
  /** Who can open it now, where the chosen answer's own words would not be true. */
  label?: string
  /** A public link signs browsers in first (the Free plan on a Paperboat edge). */
  gated: boolean
  /** It cannot be opened to anyone, on any plan. */
  closed?: boolean
  onChange: (value: Audience) => void
  disabled?: boolean
  upgradeUrl?: string
  /** False: the reader may not close it. */
  me?: boolean
  /** False: its list of people is not the reader's to change. */
  people?: boolean
  /** Also offers "My team": for a team's own link. */
  team?: boolean
  /** Another person made it. */
  theirs?: boolean
  /** In a dialog: boxed like its other fields. */
  field?: boolean
  /** What opens it to anyone, where the plan does not. */
  upgradeDetail?: string
}) {
  return (
    <Choice
      name={`audience:${name}`}
      title="Who can open it"
      field={field}
      label={label}
      value={value}
      disabled={disabled}
      min={gated && !closed ? 1 : undefined} // one answer is still a menu: it names what a plan adds
      onChange={(next) => onChange(next as Audience)}
      options={offeredAudiences({ value, gated, closed, me, people, team }).map((each) => ({
        value: each,
        ...audienceWords(each, theirs),
        ...(label && each === value && { label }),
      }))}
      last={
        gated &&
        !closed && (
          <DropdownMenuItem render={<Link href={upgradeHref(upgradeUrl)} />} className="gap-3 pr-2">
            <ChoiceText label={audiences.anyone.label} detail={upgradeDetail} />
            <span className="shrink-0 font-medium text-foreground">Upgrade</span>
          </DropdownMenuItem>
        )
      }
    />
  )
}

/** The upgrade link the server gave, kept to the console's own Billing page when it is not an http(s) URL. */
export function upgradeHref(url: string | undefined): string {
  if (!url) return "/billing"
  try {
    const parsed = new URL(url)
    return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.pathname + parsed.search : "/billing"
  } catch {
    return "/billing"
  }
}
