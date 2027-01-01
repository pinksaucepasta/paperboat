import { HeaderBar } from "@/components/header-bar"
import { WorkspaceSwitcher } from "@/components/workspace-switcher"
import { CommandPalette } from "@/components/command-palette"
import { Undrawn } from "@/components/part"
import { RequestsMenu } from "@/components/requests-menu"

export { Crumb, CrumbLink } from "@/components/header-bar"

/** The bar at the top of every page: where you are, and which machine you are looking at. */
export function PageHeader({ children, actions }: { children: React.ReactNode; actions?: React.ReactNode }) {
  return (
    <HeaderBar
      actions={
        <>
          <Undrawn />
          {actions}
          <RequestsMenu />
          <CommandPalette />
        </>
      }
    >
      <WorkspaceSwitcher />
      {children}
    </HeaderBar>
  )
}
