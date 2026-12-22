"use client"

import Link from "next/link"
import { usePathname } from "next/navigation"
import { navigationGroups, type Section } from "@/lib/sections"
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

/** `navigation` and `userMenu` are passed in so the server layout owns their Suspense boundaries. `helpLinks` sits above the footer's border. */
export function AppSidebar({
  navigation,
  helpLinks,
  userMenu,
}: {
  navigation: React.ReactNode
  helpLinks?: React.ReactNode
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
        {helpLinks && <div className="px-2 pb-1">{helpLinks}</div>}
        <div className="border-t p-2">{userMenu}</div>
      </SidebarFooter>
    </Sidebar>
  )
}

export function ActiveNavigation() {
  return <Navigation pathname={usePathname()} />
}

export function Navigation({ pathname }: { pathname: string | null }) {
  const { setOpenMobile } = useSidebar()
  const isActive = (href: string) =>
    pathname !== null &&
    (href === "/"
      ? pathname === "/" || pathname.startsWith("/machines/")
      : // Recordings are a view of Terminals.
        pathname.startsWith(href) || (href === "/terminals" && pathname.startsWith("/recordings/")))

  const item = ({ href, title, icon: Icon }: Section) => (
    <SidebarMenuItem key={href}>
      <SidebarMenuButton isActive={isActive(href)} render={<Link href={href} onClick={() => setOpenMobile(false)} />}>
        {/* Filled marks where you are, the way Tailscale and Linear do. */}
        <Icon weight={isActive(href) ? "fill" : "regular"} />
        <span>{title}</span>
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
  return navigationGroups.map((group, index) => (
    <SidebarGroup key={group.label ?? index} className="px-2 py-1">
      {group.label && <SidebarGroupLabel>{group.label}</SidebarGroupLabel>}
      <SidebarMenu>{group.items.map(item)}</SidebarMenu>
    </SidebarGroup>
  ))
}
