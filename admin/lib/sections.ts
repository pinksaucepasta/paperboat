import {
  ChartBarIcon,
  ChartLineUpIcon,
  ClockCounterClockwiseIcon,
  CoinsIcon,
  CreditCardIcon,
  HardDrivesIcon,
  LaptopIcon,
  LifebuoyIcon,
  MegaphoneIcon,
  KeyIcon,
  BugIcon,
  HeartbeatIcon,
  PulseIcon,
  SirenIcon,
  TreeStructureIcon,
  WarningIcon,
  UserIcon,
  UserGearIcon,
  UsersThreeIcon,
} from "@phosphor-icons/react/dist/ssr"
import type { Icon } from "@phosphor-icons/react/lib"
import type { Operator } from "@/lib/api"

export type Section = { href: `/${string}`; title: string; icon: Icon; roles: Operator["role"][] }

const all: Operator["role"][] = ["admin", "support", "billing", "operations"]
const people: Operator["role"][] = ["admin", "support", "billing"]
const infra: Operator["role"][] = ["admin", "operations"]

/** The server decides every read; the roles here only hide pages that role would be refused (403). */
export const sections: Section[] = [
  { href: "/overview", title: "Overview", icon: ChartBarIcon, roles: ["admin"] },
  { href: "/problems", title: "Problems", icon: SirenIcon, roles: infra },
  { href: "/users", title: "Users", icon: UserIcon, roles: people },
  { href: "/teams", title: "Teams", icon: UsersThreeIcon, roles: people },
  { href: "/machines", title: "Machines", icon: LaptopIcon, roles: all },
  { href: "/billing", title: "Billing", icon: CreditCardIcon, roles: people },
  { href: "/support", title: "Lookup", icon: LifebuoyIcon, roles: people },
  { href: "/sentry", title: "Errors", icon: BugIcon, roles: people },
  { href: "/abuse", title: "Abuse", icon: WarningIcon, roles: infra },
  { href: "/health", title: "Health", icon: PulseIcon, roles: infra },
  { href: "/infrastructure", title: "Nodes", icon: HardDrivesIcon, roles: infra },
  { href: "/fleet", title: "Fleet", icon: TreeStructureIcon, roles: infra },
  { href: "/status", title: "Status page", icon: HeartbeatIcon, roles: infra },
  { href: "/money", title: "Money", icon: CoinsIcon, roles: ["admin", "billing"] },
  { href: "/analytics", title: "Analytics", icon: ChartLineUpIcon, roles: ["admin"] },
  { href: "/announcements", title: "Announcements", icon: MegaphoneIcon, roles: ["admin"] },
  { href: "/operators", title: "Operators", icon: UserGearIcon, roles: ["admin"] },
  { href: "/keys", title: "Keys", icon: KeyIcon, roles: ["admin"] },
  { href: "/audit", title: "Audit log", icon: ClockCounterClockwiseIcon, roles: ["admin"] },
]

type Tabs<T extends string> = [T, string][]

/** Releases are an administrator's: the version floor and the release authority sit on the Fleet page. */
export const fleetTabs = (role?: Operator["role"]): Tabs<"versions" | "rollouts" | "offline" | "floor" | "authority"> => [
  ["versions", "Versions"],
  ["rollouts", "Rollouts"],
  ["offline", "Offline"],
  ...(role === "admin" ? ([["floor", "Minimum version"], ["authority", "Release authority"]] as Tabs<"floor" | "authority">) : []),
]

/** Network blocks are an administrator's; operations handles reports and hostnames. */
export const abuseTabs = (role?: Operator["role"]): Tabs<"reports" | "hostnames" | "networks"> => [
  ["reports", "Reports"],
  ["hostnames", "Blocked hostnames"],
  ...(role === "admin" ? ([["networks", "Blocked networks"]] as Tabs<"networks">) : []),
]

export const sectionsFor = (role: Operator["role"]) => sections.filter((s) => s.roles.includes(role))

const groups: { label?: string; hrefs: Section["href"][] }[] = [
  { hrefs: ["/overview", "/problems"] },
  { label: "Customers", hrefs: ["/users", "/teams", "/machines", "/billing"] },
  { label: "Support", hrefs: ["/support", "/sentry", "/abuse"] },
  { label: "Infrastructure", hrefs: ["/health", "/infrastructure", "/fleet", "/status"] },
  { label: "Business", hrefs: ["/money", "/analytics"] },
  { label: "Admin", hrefs: ["/announcements", "/operators", "/keys", "/audit"] },
]

/** The sidebar's groups, each holding only the pages this role can open. */
export const navigationFor = (role: Operator["role"]) =>
  groups
    .map((group) => ({ label: group.label, items: group.hrefs.map((href) => sections.find((s) => s.href === href)!).filter((s) => s.roles.includes(role)) }))
    .filter((group) => group.items.length > 0)
