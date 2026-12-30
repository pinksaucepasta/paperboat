"use client"

import { ArrowSquareOutIcon, UserIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useApiQuery, meQuery } from "@/lib/api"
import { useHideEmail } from "@/lib/privacy"
import { AccountMenu, accountText, initials } from "@/components/account-menu"
import { Email } from "@/components/email"
import { useHelp } from "@/components/help-links"
import { useSignOut } from "@/components/sign-out"
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/dropdown-menu"
import { useSidebar } from "@/components/sidebar"
import { Skeleton } from "@/components/ui/skeleton"

export function UserMenu() {
  const { data: me } = useApiQuery(meQuery)
  const { signOut, signOutForm } = useSignOut()
  const hideEmail = useHideEmail()
  const help = useHelp()
  const { setOpenMobile } = useSidebar()
  // Initials from the email would leak part of it while it is hidden.
  const initialsSource = me?.display_name || (hideEmail ? "" : me?.email) || ""

  return (
    <AccountMenu
      initials={initialsSource ? initials(initialsSource) : <UserIcon weight="bold" className="size-4" />}
      who={
        me ? (
          <span className={accountText}>
            {me.display_name ? (
              <>
                <span className="truncate font-medium">{me.display_name}</span>
                <Email value={me.email} className="truncate text-xs text-muted-foreground" />
              </>
            ) : (
              <Email value={me.email} className="truncate font-medium" />
            )}
          </span>
        ) : (
          <Skeleton className="h-8 flex-1" />
        )
      }
      items={
        <DropdownMenuItem render={<Link href="/account" onClick={() => setOpenMobile(false)} />}>
          <UserIcon /> Account
        </DropdownMenuItem>
      }
      help={
        help.length > 0 && (
          <>
            {help.map(({ id, title, icon: Icon, href, page }) => (
              <DropdownMenuItem
                key={id}
                render={<a href={href} {...(page && { target: "_blank", rel: "noopener noreferrer" })} />}
              >
                <Icon /> {title}
                {page && <ArrowSquareOutIcon aria-hidden className="ml-auto text-muted-foreground" />}
              </DropdownMenuItem>
            ))}
            <DropdownMenuSeparator />
          </>
        )
      }
      onSignOut={signOut}
    >
      {signOutForm}
    </AccountMenu>
  )
}
