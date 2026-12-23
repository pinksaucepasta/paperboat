"use client"

import { ShieldCheckIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { useEffect } from "react"
import { AccountMenu, accountText, initials } from "@/components/account-menu"
import { AppSidebar, NavigationGroups } from "@/components/app-sidebar"
import { ErrorBlock } from "@/components/error-block"
import { NoticesBell } from "@/components/node-notices"
import { DropdownMenuItem } from "@/components/ui/dropdown-menu"
import { SidebarInset, SidebarProvider, useSidebar } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorQuery, post, useApiQuery, type Operator } from "@/lib/api"
import { navigationFor } from "@/lib/sections"

/**
 * The operator panel: signed-in operators only. A missing or ended session goes to sign-in; any other failure of
 * `/v1/operator/me` is shown with its reference instead of a redirect (an outage is not a sign-out).
 */
export function Shell({ children }: { children: React.ReactNode }) {
  const router = useRouter()
  const pathname = usePathname()
  const me = useApiQuery<Operator>(operatorQuery.key, operatorQuery.path)
  const ended = (me.error instanceof ApiError && me.error.status === 401) || (me.data !== undefined && me.data.mfa !== "verified")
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
        navigation={<NavigationGroups groups={navigationFor(me.data.role)} isActive={(href) => pathname === href || pathname.startsWith(`${href}/`)} />}
        userMenu={
          <>
            <NoticesBell />
            <OperatorMenu operator={me.data} />
          </>
        }
      />
      <SidebarInset className="min-w-0">{children}</SidebarInset>
    </SidebarProvider>
  )
}

/** The account menu: who is signed in, Security, the theme and Sign out. */
function OperatorMenu({ operator }: { operator: Operator }) {
  const { setOpenMobile } = useSidebar()
  const router = useRouter()
  const client = useQueryClient()
  return (
    <AccountMenu
      initials={initials(operator.email)}
      who={
        <span className={accountText}>
          <span className="truncate font-medium" data-operator-email>
            {operator.email}
          </span>
          <span className="truncate text-xs text-muted-foreground capitalize">{operator.role}</span>
        </span>
      }
      items={
        <DropdownMenuItem render={<Link href="/security" onClick={() => setOpenMobile(false)} />}>
          <ShieldCheckIcon /> Security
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
