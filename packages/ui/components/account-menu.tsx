"use client"

import { DotsThreeVerticalIcon, MonitorIcon, MoonIcon, ScrollIcon, SignOutIcon, SunIcon } from "@phosphor-icons/react"
import { useTheme } from "next-themes"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from "@/components/sidebar"

const themes = [
  { value: "system", label: "System", icon: MonitorIcon },
  { value: "light", label: "Light", icon: SunIcon },
  { value: "dark", label: "Dark", icon: MoonIcon },
] as const

/** The menu at the foot of the sidebar: who is signed in, the app's own items, the theme and Sign out. */
export function AccountMenu({
  initials,
  who,
  items,
  help,
  onSignOut,
  children,
}: {
  /** What the round picture shows. */
  initials: React.ReactNode
  /** The name beside it. */
  who: React.ReactNode
  /** Menu items above the theme. */
  items: React.ReactNode
  /** Menu items below it, with their closing separator. */
  help?: React.ReactNode
  onSignOut: () => void
  /** Rendered beside the menu (a sign-out form). */
  children?: React.ReactNode
}) {
  const { theme, setTheme } = useTheme()
  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger render={<SidebarMenuButton size="lg" />}>
            <Avatar className="size-8">
              <AvatarFallback className="bg-primary text-xs font-medium text-primary-foreground">
                {initials}
              </AvatarFallback>
            </Avatar>
            {who}
            <DotsThreeVerticalIcon weight="bold" className="text-muted-foreground" />
          </DropdownMenuTrigger>
          <DropdownMenuContent side="top" align="start" className="w-(--anchor-width) min-w-56">
            {items}
            <DropdownMenuSeparator />
            {/* Three choices side by side; menu items, so that the arrow keys reach them. */}
            <DropdownMenuRadioGroup
              aria-label="Theme"
              className="flex"
              value={theme ?? "system"}
              onValueChange={(next) => setTheme(String(next))}
            >
              {themes.map(({ value, label, icon: ItemIcon }) => (
                <DropdownMenuRadioItem
                  key={value}
                  value={value}
                  closeOnClick={false}
                  className="h-8 min-h-0 flex-1 justify-center gap-1.5 border border-transparent px-1.5 py-0 text-muted-foreground data-checked:bg-muted data-checked:text-foreground dark:data-checked:border-input dark:data-checked:bg-input/30 [&>[data-slot=dropdown-menu-radio-item-indicator]]:hidden"
                >
                  <ItemIcon /> {label}
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
            <DropdownMenuSeparator />
            {help}
            <DropdownMenuItem render={<a href="/third-party-notices.txt" target="_blank" rel="noreferrer" />}>
              <ScrollIcon /> Open-source licences
            </DropdownMenuItem>
            <DropdownMenuItem onClick={onSignOut}>
              <SignOutIcon /> Sign out
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        {children}
      </SidebarMenuItem>
    </SidebarMenu>
  )
}

/** The name beside the picture, and a muted line under it. */
export const accountText = "flex min-w-0 flex-1 flex-col text-left leading-tight"

export function initials(name: string): string {
  const words = name.split(/[\s@._-]+/).filter(Boolean)
  return ((words[0]?.[0] ?? "") + (words[1]?.[0] ?? "")).toUpperCase() || "·"
}
