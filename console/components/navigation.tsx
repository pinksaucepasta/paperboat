"use client"

import { usePathname } from "next/navigation"
import { navigationGroups } from "@/lib/sections"
import { NavigationGroups } from "@/components/app-sidebar"

export function ActiveNavigation() {
  return <Navigation pathname={usePathname()} />
}

export function Navigation({ pathname }: { pathname: string | null }) {
  const isActive = (href: string) =>
    pathname !== null &&
    (href === "/"
      ? pathname === "/" || pathname.startsWith("/machines/")
      : // A preview is in the Tunnels list, a recording in Terminals.
        pathname.startsWith(href) ||
        (href === "/tunnels" && pathname.startsWith("/previews")) ||
        (href === "/terminals" && pathname.startsWith("/recordings/")))
  return <NavigationGroups groups={navigationGroups} isActive={isActive} />
}
