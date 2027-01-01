"use client"

import { usePathname } from "next/navigation"
import { useFeature, useFeatures } from "@/lib/features"
import { navigationGroups, served } from "@/lib/sections"
import { useHydrated } from "@/lib/use-hydrated"
import { NavigationGroups } from "@/components/app-sidebar"
import { withCount } from "@/components/shell-scripts"

export function ActiveNavigation() {
  return <Navigation pathname={usePathname()} />
}

export function Navigation({ pathname }: { pathname: string | null }) {
  const isActive = (href: string) =>
    pathname !== null &&
    (href === "/"
      ? pathname === "/" || pathname.startsWith("/machines/")
      : // A recording is in Terminals.
        pathname.startsWith(href) || (href === "/terminals" && pathname.startsWith("/recordings/")))
  const known = useFeatures()
  const billing = useFeature("billing")
  const features = known ?? (billing ? ["billing"] : [])
  const hydrated = useHydrated()
  const groups = navigationGroups.map((group) => ({
    ...group,
    items: group.items.filter((item) => served(item, features)),
  }))
  return (
    <>
      <NavigationGroups groups={groups} isActive={isActive} />
      {/* The first HTML is the same for every server: one that sells nothing had no Billing the last time. */}
      {!hydrated && (
        <script
          // A function's source differs between the server's build and the browser's.
          suppressHydrationWarning
          dangerouslySetInnerHTML={{
            __html: withCount(
              "feature:billing",
              `if(n==="0")s.parentNode.querySelector('a[href="/billing"]').closest("li").hidden=true`,
            ),
          }}
        />
      )}
    </>
  )
}
