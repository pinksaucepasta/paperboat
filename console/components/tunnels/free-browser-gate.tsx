"use client"

import { CaretDownIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { billingQuery } from "@/lib/billing"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Who can open a preview or tunnel. On the Free plan a public link on a Paperboat edge lets APIs, webhooks and
 * WebSockets through, but a browser page load signs in first and admits only the owner until people are added
 * (server browseraccess, applyNavigationGate). So the same `public` mode reads differently there, and the fully
 * open choice is listed as what Pro adds.
 */

export type Audience = "public" | "private"
/** `team` is set from pb or by the workspace's policy; the console shows it and can change it to one of the other two. */
export type Mode = Audience | "team"

const anyone = { label: "Anyone with the link", detail: "Nobody signs in. Only the app’s own login protects it." }

/** Each choice's name and what it means, as the menu compares them. */
export const audiences = (gated: boolean): Record<Mode, { label: string; detail: string }> => ({
  public: gated
    ? {
        label: "You, plus webhooks and APIs",
        detail: "You sign in to open it in a browser. Webhooks and APIs get through without signing in.",
      }
    : anyone,
  private: {
    label: "Only people you choose",
    detail: "You and the people you add sign in. APIs and webhooks have to as well.",
  },
  team: { label: "Your team", detail: "Team members sign in to open it." },
})

/** Who can open a link that has just been made, said plainly. */
export const whoCanOpen = (link: { access_mode: string; effective_access?: string }) =>
  isGated(link)
    ? "Only you can open it in a browser, until you add people on its page. APIs and webhooks pass."
    : link.access_mode === "private"
      ? "Only you can open it, until you add people on its page."
      : link.access_mode === "team"
        ? "Team members you give access can open it."
        : "Anyone with the link can open it."

/** True when the selected workspace's plan gates browser page loads (billing browser_sign_in_required). */
export function useBrowserGated(): boolean {
  const workspace = useWorkspace()
  const billing = useApiQuery(billingQuery(workspace))
  return billing.data?.browser_sign_in_required === true
}

/** A resource the server marked signin_required_free (effective_access on read and list). */
export const isGated = (resource: { effective_access?: string }) => resource.effective_access === "signin_required_free"

/** Who can open it, changed in place: the menu compares the choices, and names what Pro adds where the plan lacks it. */
export function AudienceChoice({
  name,
  value,
  gated,
  onChange,
  disabled,
  upgradeUrl,
  team = value === "team",
}: {
  /** Names this menu among those on a page: an open menu survives the static shell → server page swap. */
  name: string
  value: Mode
  gated: boolean
  onChange: (value: Mode) => void
  disabled?: boolean
  upgradeUrl?: string
  /** Offers the team as well: a form that starts on it keeps it to go back to. */
  team?: boolean
}) {
  const [open, setOpen] = useShellState(`free-browser-gate.tsx:open:${name}`, false)
  const options = audiences(gated)
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger
        disabled={disabled}
        aria-label={`Who can open it: ${options[value].label}`}
        className="inline-flex items-center gap-1 rounded-sm text-left font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
      >
        {options[value].label}
        <CaretDownIcon className="size-3 shrink-0 text-muted-foreground" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-80 max-w-[calc(100vw-2rem)]">
        {gated && (
          <DropdownMenuItem render={<Link href={upgradeHref(upgradeUrl)} />} className="items-start gap-3 pr-2">
            <Option label={anyone.label} detail="Nobody signs in. Included in Pro, or free on your own edge." />
            <span className="shrink-0 font-medium text-foreground">Upgrade</span>
          </DropdownMenuItem>
        )}
        <DropdownMenuRadioGroup value={value} onValueChange={(next) => onChange(next as Mode)}>
          {(["public", "private", ...(team ? ["team" as const] : [])] as const).map((entry) => (
            <DropdownMenuRadioItem key={entry} value={entry} closeOnClick>
              <Option {...options[entry]} />
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function Option({ label, detail }: { label: string; detail: string }) {
  return (
    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
      <span className="text-sm">{label}</span>
      <span className="text-muted-foreground">{detail}</span>
    </span>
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
