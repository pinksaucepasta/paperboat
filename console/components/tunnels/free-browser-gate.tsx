"use client"

import Link from "next/link"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { billingQuery } from "@/lib/billing"
import type { Preview, Tunnel } from "@/lib/tunnels"
import { Choice, ChoiceText } from "@/components/choice"
import { DropdownMenuItem } from "@/components/ui/dropdown-menu"

/*
 * Who can open a tunnel. The server keeps an access mode and, for a browser, a list of people; the console offers the
 * five answers they add up to:
 *   private, nobody listed   only me: browsers and code sign in, and only the owner may
 *   private, with a list     the people in it as well
 *   public, browsers limited anyone's code gets through, a browser signs in: the Free plan's public link on a Paperboat
 *                            edge (server browseraccess, applyNavigationGate), or a public one with a list
 *   public                   anyone
 *   team                     set from pb or by the workspace's policy
 */

export type Mode = "public" | "private" | "team"
export type Audience = "me" | "people" | "webhooks" | "anyone" | "team"

export const audiences: Record<Audience, { label: string; detail: string }> = {
  me: { label: "Only me", detail: "Nobody else, from a browser or from code." },
  people: { label: "People I choose", detail: "They sign in." },
  webhooks: { label: "Only me, webhooks open", detail: "Anyone can call it from code. In a browser, only you." },
  anyone: { label: "Anyone with the link", detail: "Nobody signs in." },
  team: { label: "My team", detail: "Members sign in." },
}

/** Nobody signs in to a TCP or UDP address. A private TCP tunnel has none: only its owner's machines reach it, with pb. */
export const portAudiences = {
  public: { label: "Anyone with the address", detail: "Nobody signs in." },
  private: { label: "Only me", detail: "From my machines, with pb." },
}

/** What a new link asks the server for. */
export const modeOf = (audience: Audience): Mode =>
  audience === "team" ? "team" : audience === "me" || audience === "people" ? "private" : "public"

/** What a workspace's default access mode means for a new link. */
export const audienceOf = (mode: Mode, gated: boolean): Audience =>
  mode === "team" ? "team" : mode === "private" ? "me" : gated ? "webhooks" : "anyone"

/** A resource the server marked signin_required_free (effective_access on read and list). */
export const isGated = (resource: { effective_access?: string }) => resource.effective_access === "signin_required_free"

/** Who can open a link now. `allowed_viewers` is how many people its lists let in; without a list it is absent. */
export const linkAudience = (link: Preview | Tunnel): Audience => {
  if (link.access_mode === "private") return link.allowed_viewers ? "people" : "me"
  if (link.access_mode === "public" && !isGated(link) && link.allowed_viewers !== undefined) return "webhooks"
  return audienceOf(link.access_mode, isGated(link))
}

/** The same in words, for the list and the link's page. */
export function whoOpens(link: Preview | Tunnel): { label: string; detail: string } {
  if (link.target?.scheme === "tcp" || link.target?.scheme === "udp")
    return portAudiences[link.access_mode === "public" ? "public" : "private"]
  const audience = linkAudience(link)
  return audience === "webhooks" && link.allowed_viewers
    ? { label: "People I choose, webhooks open", detail: "Anyone can call it from code. In a browser, only you and them." }
    : audiences[audience]
}

/** Who can open a link that has just been made, said plainly. */
export const whoCanOpen = (link: Preview | Tunnel) =>
  ({
    me: "Only you can open it, until you add people on its page.",
    people: "Only you and the people you added can open it.",
    webhooks: "In a browser only you can open it, until you add people on its page. Anyone can call it from code.",
    anyone: "Anyone with the link can open it.",
    team: "Team members you give access can open it.",
  })[linkAudience(link)]

/** True when the selected workspace's plan gates browser page loads (billing browser_sign_in_required). */
export function useBrowserGated(): boolean {
  const workspace = useWorkspace()
  const billing = useApiQuery(billingQuery(workspace))
  return billing.data?.browser_sign_in_required === true
}

/** Who can open it, as a choice: the menu compares the options, and names what Pro adds where the plan lacks it. */
export function AudienceChoice({
  name,
  value,
  gated,
  onChange,
  disabled,
  upgradeUrl,
  team,
  field,
}: {
  /** Names this menu among those on a page: an open menu survives the static shell → server page swap. */
  name: string
  value: Audience
  /** A public link signs browsers in first (the Free plan on a Paperboat edge). */
  gated: boolean
  onChange: (value: Audience) => void
  disabled?: boolean
  upgradeUrl?: string
  /** Also offers "My team": for a team's own link. */
  team?: boolean
  /** In a dialog: boxed like its other fields. */
  field?: boolean
}) {
  const offered: Audience[] = [
    "me",
    "people",
    ...(gated || value === "webhooks" ? (["webhooks"] as const) : []),
    ...(gated ? [] : (["anyone"] as const)),
    ...(team || value === "team" ? (["team"] as const) : []),
  ]
  return (
    <Choice
      name={`audience:${name}`}
      title="Who can open it"
      field={field}
      value={value}
      disabled={disabled}
      onChange={(next) => onChange(next as Audience)}
      options={offered.map((each) => ({ value: each, ...audiences[each] }))}
      last={
        gated && (
          <DropdownMenuItem render={<Link href={upgradeHref(upgradeUrl)} />} className="gap-3 pr-2">
            <ChoiceText label={audiences.anyone.label} detail="In Pro, or on your own edge." />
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
