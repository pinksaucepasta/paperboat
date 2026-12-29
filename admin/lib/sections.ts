import {
  BugIcon,
  ChartLineUpIcon,
  ClockCounterClockwiseIcon,
  GearIcon,
  GlobeHemisphereWestIcon,
  HardDrivesIcon,
  HouseIcon,
  LaptopIcon,
  MegaphoneIcon,
  PackageIcon,
  ShieldWarningIcon,
  UserIcon,
  UsersThreeIcon,
} from "@phosphor-icons/react/dist/ssr"
import type { NavigationItem } from "@/components/app-sidebar"
import { can, type Role } from "@/lib/api"

type Page = NavigationItem & { roles: Role[] }

const everyone: Role[] = ["admin", "support", "billing", "operations"]

/** The sidebar. The server decides every read; the roles here only hide the pages a role would be refused. */
const groups: { label?: string; items: Page[] }[] = [
  {
    items: [
      { href: "/overview", title: "Overview", icon: HouseIcon, roles: everyone },
      { href: "/errors", title: "Errors", icon: BugIcon, roles: can.people },
    ],
  },
  {
    label: "Customers",
    items: [
      { href: "/users", title: "Users", icon: UserIcon, roles: can.people },
      { href: "/teams", title: "Teams", icon: UsersThreeIcon, roles: can.people },
      { href: "/machines", title: "Machines", icon: LaptopIcon, roles: everyone },
      { href: "/abuse", title: "Abuse", icon: ShieldWarningIcon, roles: can.operate },
    ],
  },
  {
    label: "Service",
    items: [
      { href: "/regions", title: "Regions", icon: GlobeHemisphereWestIcon, roles: can.operate },
      { href: "/servers", title: "Servers", icon: HardDrivesIcon, roles: can.operate },
      { href: "/releases", title: "Releases", icon: PackageIcon, roles: can.operate },
      { href: "/announcements", title: "Announcements", icon: MegaphoneIcon, roles: can.admin },
    ],
  },
  {
    label: "Admin",
    items: [
      { href: "/analytics", title: "Analytics", icon: ChartLineUpIcon, roles: can.admin },
      { href: "/audit", title: "Audit log", icon: ClockCounterClockwiseIcon, roles: can.admin },
      { href: "/settings", title: "Settings", icon: GearIcon, roles: everyone },
    ],
  },
]

/** Pages that need something the server may not have: analytics that are connected, releases it publishes. */
const connected: Record<string, string> = {
  "/analytics": "analytics",
  "/releases": "releases",
}

/** The groups with only the pages this role can open. A server with its own accounts has people, not customers, and no abuse reports. */
export const navigationFor = (role: Role, features?: string[]) => {
  const own = Boolean(features?.includes("own_accounts"))
  return groups
    .map((group) => ({
      label: group.label === "Customers" && own ? "People" : group.label,
      items: group.items
        .filter(
          (page) =>
            page.roles.includes(role) &&
            (!features || !connected[page.href] || features.includes(connected[page.href])),
        )
        .map((page) => (page.href === "/abuse" && own ? { ...page, title: "Blocked addresses" } : page)),
    }))
    .filter((group) => group.items.length > 0)
}

export const pagesFor = (role: Role, features?: string[]) =>
  navigationFor(role, features).flatMap((group) => group.items)

/** Pages matching a command-search query for this operator. */
export const matchingPages = (role: Role, features: string[] | undefined, query: string) =>
  pagesFor(role, features).filter((page) => page.title.toLowerCase().includes(query.trim().toLowerCase()))
