"use client"

import { UserGearIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { useEffect } from "react"
import { AccountMenu, accountText, initials } from "@/components/account-menu"
import { loadActionDialog } from "@/components/action-dialog"
import { AppSidebar, NavigationGroups } from "@/components/app-sidebar"
import { ErrorBlock } from "@/components/error-block"
import { operatorName } from "@/components/links"
import { MaintenanceBar } from "@/components/maintenance-bar"
import { DropdownMenuItem } from "@/components/ui/dropdown-menu"
import { SidebarInset, SidebarProvider, useSidebar } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorQuery, post, useApiQuery, type Operator, type Role } from "@/lib/api"
import { useLoadWhenIdle } from "@/lib/load-later"
import { useOpenProblems } from "@/lib/problems"
import { navigationFor } from "@/lib/sections"

/**
 * The operator panel: signed-in operators only. A missing or ended session goes to sign-in; any other failure of
 * `/v1/operator/me` is shown with its reference instead of a redirect (an outage is not a sign-out).
 */
export function Shell({ children }: { children: React.ReactNode }) {
  useLoadWhenIdle(loadActionDialog)
  const router = useRouter()
  const pathname = usePathname()
  const me = useApiQuery<Operator>(operatorQuery.key, operatorQuery.path)
  const ended =
    (me.error instanceof ApiError && me.error.status === 401) || (me.data !== undefined && me.data.mfa !== "verified")
  useEffect(() => {
    if (ended) router.replace(`/login?return_to=${encodeURIComponent(pathname)}`)
  }, [ended, router, pathname])
  if (me.isError && !ended) return <ErrorBlock what="your session" error={me.error} retry={() => me.refetch()} />
  if (!me.data || ended) {
    return (
      <div className="flex h-svh items-center justify-center" data-state="loading">
        <Skeleton className="h-4 w-40" />
      </div>
    )
  }
  return (
    <SidebarProvider>
      <AppSidebar
        navigation={<Navigation role={me.data.role} features={me.data.features} pathname={pathname} />}
        userMenu={<OperatorMenu operator={me.data} />}
      />
      <SidebarInset className="min-w-0">
        <MaintenanceBar />
        {children}
      </SidebarInset>
    </SidebarProvider>
  )
}

/** The menu; Overview says how many problems are open. */
function Navigation({ role, features, pathname }: { role: Role; features: string[]; pathname: string }) {
  const open = useOpenProblems().open?.length ?? 0
  return (
    <NavigationGroups
      groups={navigationFor(role, features)}
      isActive={(href) => pathname === href || pathname.startsWith(`${href}/`)}
      badge={(href) => (href === "/overview" && open > 0 ? open : undefined)}
    />
  )
}

/** The account menu: who is signed in, their own sign-in settings, the theme and Sign out. */
function OperatorMenu({ operator }: { operator: Operator }) {
  const { setOpenMobile } = useSidebar()
  const router = useRouter()
  const client = useQueryClient()
  return (
    <AccountMenu
      initials={initials(operatorName(operator))}
      who={
        <span className={accountText}>
          <span className="truncate font-medium" data-operator-name>
            {operatorName(operator)}
          </span>
          <span className="truncate text-xs text-muted-foreground capitalize">{operator.role}</span>
        </span>
      }
      items={
        <DropdownMenuItem render={<Link href="/settings?tab=me" onClick={() => setOpenMobile(false)} />}>
          <UserGearIcon /> My sign-in
        </DropdownMenuItem>
      }
      onSignOut={async () => {
        await post("/v1/operator/logout").catch(() => {})
        client.clear()
        router.replace("/login")
      }}
    />
  )
}
