"use client"

import { BookOpenIcon, LifebuoyIcon } from "@phosphor-icons/react"
import { helpLinks } from "@/lib/help-links"
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from "@/components/ui/sidebar"

/** Docs (new tab) and Support (mail) at the bottom of the sidebar, above the account menu. The NEXT_PUBLIC_ names are read literally so the build inlines them. */
export function HelpLinks() {
  const { docsHref, supportHref } = helpLinks(process.env.NEXT_PUBLIC_PAPERBOAT_DOCS_URL, process.env.NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL)
  if (!docsHref && !supportHref) return null
  return (
    <SidebarMenu className="mb-1">
      {docsHref && (
        <SidebarMenuItem>
          <SidebarMenuButton render={<a href={docsHref} target="_blank" rel="noopener noreferrer" />}>
            <BookOpenIcon />
            <span>Docs</span>
          </SidebarMenuButton>
        </SidebarMenuItem>
      )}
      {supportHref && (
        <SidebarMenuItem>
          <SidebarMenuButton render={<a href={supportHref} />}>
            <LifebuoyIcon />
            <span>Support</span>
          </SidebarMenuButton>
        </SidebarMenuItem>
      )}
    </SidebarMenu>
  )
}
