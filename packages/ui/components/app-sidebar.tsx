"use client"

import Link from "next/link"
import type { Icon } from "@phosphor-icons/react/lib"
import { BrandBar } from "@/components/brand-bar"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/sidebar"

/** `navigation` and `userMenu` are passed in so the server layout owns their Suspense boundaries. */
export function AppSidebar({
  navigation,
  userMenu,
  tag,
}: {
  navigation: React.ReactNode
  userMenu: React.ReactNode
  /** A label at the right of the brand bar. */ tag?: string
}) {
  const { setOpenMobile } = useSidebar()
  return (
    <Sidebar>
      {/* Same height as the page header; the logo's gradient, with the boat animation in BrandBar. */}
      <SidebarHeader className="brand-bar h-(--header-height) justify-center overflow-hidden border-b px-4 py-0 text-white">
        <BrandBar tag={tag} onNavigate={() => setOpenMobile(false)} />
      </SidebarHeader>
      <SidebarContent>
        <div className="flex flex-col py-2">{navigation}</div>
      </SidebarContent>
      <SidebarFooter className="gap-0 p-0">
        <div className="border-t p-2">{userMenu}</div>
      </SidebarFooter>
    </Sidebar>
  )
}

export type NavigationItem = { href: string; title: string; icon: Icon }

/** The sidebar's links, in groups; `isActive` says which of them the open page belongs to, `badge` how much waits there. */
export function NavigationGroups({
  groups,
  isActive,
  badge,
  prefetch,
}: {
  groups: readonly { label?: string; items: readonly NavigationItem[] }[]
  isActive: (href: string) => boolean
  badge?: (href: string) => number | undefined
  /** Next's `prefetch`: true fetches the whole page ahead, for an app whose pages have no static shell. */
  prefetch?: true
}) {
  const { setOpenMobile } = useSidebar()
  const item = ({ href, title, icon: Icon }: NavigationItem) => (
    // The console hides Billing with a script before React takes over (components/navigation.tsx).
    <SidebarMenuItem key={href} suppressHydrationWarning>
      <SidebarMenuButton
        isActive={isActive(href)}
        render={<Link href={href} prefetch={prefetch} onClick={() => setOpenMobile(false)} />}
      >
        {/* Filled marks where you are. */}
        <Icon weight={isActive(href) ? "fill" : "regular"} />
        <span>{title}</span>
      </SidebarMenuButton>
      {badge?.(href) !== undefined && <SidebarMenuBadge>{badge(href)}</SidebarMenuBadge>}
    </SidebarMenuItem>
  )
  return groups.map((group, index) => (
    <SidebarGroup key={group.label ?? index} className="px-2 py-1">
      {group.label && <SidebarGroupLabel>{group.label}</SidebarGroupLabel>}
      <SidebarMenu>{group.items.map(item)}</SidebarMenu>
    </SidebarGroup>
  ))
}
