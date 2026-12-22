import Link from "next/link"
import { Children, Fragment } from "react"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { cn } from "@/lib/utils"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { WorkspaceSwitcher } from "@/components/workspace-switcher"
import { CommandPalette } from "@/components/command-palette"
import { RequestsMenu } from "@/components/requests-menu"

/** The bar at the top of every page: where you are, and which machine you are looking at. */
export function PageHeader({
  children,
  actions,
  lists = 1,
}: {
  children: React.ReactNode
  actions?: React.ReactNode
  /** How many of the crumbs are lists, before the open item (a preview's are Tunnels and Previews). */
  lists?: number
}) {
  const crumbs = [<WorkspaceSwitcher key="workspace" />, ...Children.toArray(children)]
  // A phone has room for three: a longer path drops the first list's crumb, and a page below an item keeps its own name whole.
  const deep = crumbs.length > 3
  const gives = Math.min(lists + 1, crumbs.length - 1)
  return (
    <header className="sticky top-0 z-30 flex h-(--header-height) shrink-0 items-center gap-2 border-b bg-background/80 px-4 backdrop-blur md:px-6">
      {/* A full-size touch target on phones; the sidebar is a sheet there. */}
      <SidebarTrigger size="icon" className="-ml-2 size-10 md:hidden [&_svg]:size-5" />
      <Breadcrumb className="min-w-0 flex-1">
        <BreadcrumbList className="flex-nowrap text-sm">
          {crumbs.map((crumb, index) => (
            <Fragment key={index}>
              {index > 0 && <BreadcrumbSeparator className={cn(deep && index === 1 && "max-sm:hidden")} />}
              {/* When the path is too long the open item's name gives way: the page's title repeats it in full. */}
              <BreadcrumbItem
                className={cn(
                  "min-w-0",
                  index !== gives && "shrink-0 max-sm:max-w-28 sm:max-lg:max-w-40 lg:max-w-64",
                  deep && index === 1 && "max-sm:hidden",
                )}
              >
                {crumb}
              </BreadcrumbItem>
            </Fragment>
          ))}
        </BreadcrumbList>
      </Breadcrumb>
      {actions}
      <RequestsMenu />
      <CommandPalette />
    </header>
  )
}

export function Crumb({ children }: { children: React.ReactNode }) {
  return <BreadcrumbPage className="truncate font-medium">{children}</BreadcrumbPage>
}

export function CrumbLink({ href, children }: { href: string; children: React.ReactNode }) {
  return (
    <BreadcrumbLink
      className="truncate rounded-sm outline-none focus-visible:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
      render={<Link href={href} />}
    >
      {children}
    </BreadcrumbLink>
  )
}
