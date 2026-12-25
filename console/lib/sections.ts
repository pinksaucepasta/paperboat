import {
  ChartBarIcon,
  ClockCounterClockwiseIcon,
  CreditCardIcon,
  FolderIcon,
  KeyIcon,
  LaptopIcon,
  LockKeyIcon,
  PlugsIcon,
  RobotIcon,
  ScrollIcon,
  ShareNetworkIcon,
  ShieldCheckIcon,
  SwapIcon,
  TerminalWindowIcon,
  UsersThreeIcon,
} from "@phosphor-icons/react/dist/ssr"
import type { Icon } from "@phosphor-icons/react/lib"

export type Section = {
  href: "/" | `/${string}`
  title: string
  icon: Icon
  /** Sections whose content belongs to individual machines get a machine picker. */
  machineScoped: boolean
  /** Listed only where the server has it (lib/features.ts). */
  feature?: string
  /** Shown one machine at a time: the picker offers no "All machines". */
  oneMachine?: boolean
}

export const machinesSection: Section = { href: "/", title: "Machines", icon: LaptopIcon, machineScoped: false }

export const sections = {
  terminals: { href: "/terminals", title: "Terminals", icon: TerminalWindowIcon, machineScoped: true },
  files: { href: "/files", title: "Files", icon: FolderIcon, machineScoped: true, oneMachine: true },
  tunnels: { href: "/tunnels", title: "Tunnels", icon: PlugsIcon, machineScoped: true },
  environment: { href: "/environment", title: "Environment", icon: KeyIcon, machineScoped: true },
  config: { href: "/config", title: "Config sync", icon: SwapIcon, machineScoped: true },
  network: { href: "/network", title: "Network", icon: ShareNetworkIcon, machineScoped: false },
  usage: { href: "/usage", title: "Usage", icon: ChartBarIcon, machineScoped: true },
  logs: { href: "/logs", title: "Logs", icon: ClockCounterClockwiseIcon, machineScoped: true },
  access: { href: "/access", title: "Access", icon: ShieldCheckIcon, machineScoped: false },
  recipes: { href: "/recipes", title: "Recipes", icon: ScrollIcon, machineScoped: false },
  agents: { href: "/settings/agents", title: "AI agents", icon: RobotIcon, machineScoped: false },
  team: { href: "/team", title: "Team", icon: UsersThreeIcon, machineScoped: false },
  billing: { href: "/billing", title: "Billing", icon: CreditCardIcon, machineScoped: false, feature: "billing" },
} satisfies Record<string, Section>

/**
 * Sidebar order. Machines is home and stands alone. Connect holds the daily ways into a machine, most
 * used first (Terminals lead as the hero); things set up once go under Configure, things you check under Monitor.
 */
export const navigationGroups: { label?: string; items: Section[] }[] = [
  { items: [machinesSection] },
  { label: "Connect", items: [sections.terminals, sections.tunnels, sections.files] },
  { label: "Configure", items: [sections.recipes, sections.environment, sections.config, sections.network] },
  { label: "Monitor", items: [sections.usage, sections.logs] },
  { label: "Workspace", items: [sections.team, sections.access, sections.agents, sections.billing] },
]

/** Whether this server's list has what an entry needs. */
export const served = (entry: { title: string; feature?: string; without?: string }, features: string[] | undefined) =>
  (!entry.feature || (features?.includes(entry.feature) ?? false)) &&
  !(entry.without && features?.includes(entry.without))

/** API tokens are a tab of Access; ⌘K opens it by name like a page. */
export const apiTokensPage = { href: "/access?tab=tokens", title: "API tokens", icon: LockKeyIcon } as const

/** Network tabs: each is a route under /network, which shows the first. */
export const networkTabs = [
  { slug: "domains", title: "Domains" },
  { slug: "regions", title: "Regions" },
] as const

/** Environment tabs: each is a route under /environment (Variables is /environment itself). */
export const environmentTabs: { slug: string; title: string }[] = [
  { slug: "", title: "Variables" },
  { slug: "vaults", title: "Vaults" },
  { slug: "settings", title: "Settings" },
]

/**
 * Machine tabs, in the sidebar's order. Each is a route under /machines/<id>, so the list can grow without crowding the page.
 */
export const machineTabs: { slug: string; title: string }[] = [
  { slug: "", title: "Overview" },
  { slug: "terminals", title: "Terminals" },
  { slug: "tunnels", title: "Tunnels" },
  { slug: "services", title: "Services" },
  { slug: "files", title: "Files" },
  { slug: "environment", title: "Environment" },
  { slug: "config", title: "Config sync" },
  { slug: "usage", title: "Usage" },
  { slug: "logs", title: "Logs" },
  { slug: "recordings", title: "Recordings" },
]
