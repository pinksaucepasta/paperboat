"use client"

import { UserGearIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { useEffect } from "react"
import { AccountMenu, accountText, initials } from "@/components/account-menu"
import { loadActionDialog } from "@/components/action-dialog"
import { AppSidebar, NavigationGroups } from "@/components/app-sidebar"
import { ErrorBlock } from "@/components/error-block"
import { HeaderBar } from "@/components/header-bar"
import { errorToast } from "@/components/error-reference"
import { operatorName } from "@/components/links"
import { MaintenanceBar } from "@/components/maintenance-bar"
import { DropdownMenuItem } from "@/components/dropdown-menu"
import { SidebarInset, SidebarProvider, useSidebar } from "@/components/sidebar"
import { ApiError, operatorQuery, post, useApiQuery, type Operator, type Role } from "@/lib/api"
import { useLoadWhenIdle } from "@/lib/load-later"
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
  // The server knows the operator already (OperatorFromServer); without its answer only the frame stands.
  if (!me.data || ended) {
    return (
      <SidebarProvider>
        <AppSidebar tag="Admin" navigation={null} userMenu={null} />
        <SidebarInset className="min-w-0" data-state="loading">
          <HeaderBar>{null}</HeaderBar>
        </SidebarInset>
      </SidebarProvider>
    )
  }
  return (
    <SidebarProvider>
      <AppSidebar
        tag="Admin"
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

function Navigation({ role, features, pathname }: { role: Role; features: string[]; pathname: string }) {
  return (
    <NavigationGroups
      groups={navigationFor(role, features)}
      prefetch
      isActive={(href) => pathname === href || pathname.startsWith(`${href}/`)}
    />
  )
}

/** The account menu: who is signed in, their own sign-in settings, the theme and Sign out. */
function OperatorMenu({ operator }: { operator: Operator }) {
  const { setOpenMobile } = useSidebar()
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
        try {
          await post("/v1/operator/logout")
        } catch (error) {
          return errorToast("Couldn’t sign out", error)
        }
        // A whole page load: nothing of this operator stays, neither answers nor pages fetched ahead.
        window.location.assign("/login")
      }}
    />
  )
}
