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
      { href: "/servers", title: "Main servers", icon: HardDrivesIcon, roles: can.operate },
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

/** A server that publishes no releases of pb and pbh calls that page Updates. */
const named = (page: Page, features?: string[]) => (page.href === "/releases" && features && !features.includes("releases") ? { ...page, title: "Updates" } : page)

/** The groups with only the pages this role can open. */
export const navigationFor = (role: Role, features?: string[]) =>
  groups
    .map((group) => ({ ...group, items: group.items.filter((page) => page.roles.includes(role)).map((page) => named(page, features)) }))
    .filter((group) => group.items.length > 0)

export const pagesFor = (role: Role, features?: string[]) => navigationFor(role, features).flatMap((group) => group.items)
