"use client"

import Link from "next/link"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { billingQuery } from "@/lib/billing"

/**
 * On the Free plan a public preview or HTTP tunnel on a Paperboat edge is public for APIs, webhooks and WebSockets,
 * but a browser page load signs in first (the owner or an allowed viewer). The console says that plainly instead of
 * "Anyone with the address", like ngrok's free tier names its browser interstitial up front.
 */
export const publicLabel = (gated: boolean) => (gated ? "Anyone, browsers sign in" : "Anyone with the address")

export const gatedNote =
  "On Free, browser visitors sign in first; APIs and webhooks still pass. Fully public on Pro or on your own edge."

/** True when the selected workspace's plan gates browser page loads (billing browser_sign_in_required). */
export function useBrowserGated(): boolean {
  const workspace = useWorkspace()
  const billing = useApiQuery(billingQuery(workspace))
  return billing.data?.browser_sign_in_required === true
}

/** A resource the server marked signin_required_free (effective_access on read and list). */
export const isGated = (resource: { effective_access?: string }) => resource.effective_access === "signin_required_free"

/** The one line under a Free public choice, with the way to lift it. */
export function GatedNote({ upgradeHref = "/billing" }: { upgradeHref?: string }) {
  return (
    <p className="text-xs text-muted-foreground">
      {gatedNote}{" "}
      <Link href={upgradeHref} className="font-medium text-foreground underline-offset-4 hover:underline">
        Upgrade
      </Link>
    </p>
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
