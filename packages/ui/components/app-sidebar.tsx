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
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/ui/sidebar"

/** `navigation` and `userMenu` are passed in so the server layout owns their Suspense boundaries. */
export function AppSidebar({
  navigation,
  userMenu,
}: {
  navigation: React.ReactNode
  userMenu: React.ReactNode
}) {
  const { setOpenMobile } = useSidebar()
  return (
    <Sidebar>
      {/* Same height as the page header; the logo's gradient, with the boat animation in BrandBar. */}
      <SidebarHeader className="brand-bar h-(--header-height) justify-center overflow-hidden border-b px-4 py-0 text-white">
        <BrandBar onNavigate={() => setOpenMobile(false)} />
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

export type NavigationItem = { href: string; title: string; icon: Icon; /** At the right end, such as a count. */ badge?: React.ReactNode }

/** The sidebar's links, in groups; `isActive` says which of them the open page belongs to. */
export function NavigationGroups({
  groups,
  isActive,
}: {
  groups: readonly { label?: string; items: readonly NavigationItem[] }[]
  isActive: (href: string) => boolean
}) {
  const { setOpenMobile } = useSidebar()
  const item = ({ href, title, icon: Icon, badge }: NavigationItem) => (
    <SidebarMenuItem key={href}>
      <SidebarMenuButton isActive={isActive(href)} render={<Link href={href} onClick={() => setOpenMobile(false)} />}>
        {/* Filled marks where you are, the way Tailscale and Linear do. */}
        <Icon weight={isActive(href) ? "fill" : "regular"} />
        <span>{title}</span>
        {badge}
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
  return groups.map((group, index) => (
    <SidebarGroup key={group.label ?? index} className="px-2 py-1">
      {group.label && <SidebarGroupLabel>{group.label}</SidebarGroupLabel>}
      <SidebarMenu>{group.items.map(item)}</SidebarMenu>
    </SidebarGroup>
  ))
}
