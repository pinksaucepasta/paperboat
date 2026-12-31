"use client"

import { usePathname, useSelectedLayoutSegment } from "next/navigation"
import { MachineOverview } from "@/components/machine-overview"
import { MachineLogs } from "@/components/logs/logs-page"
import { MachineConfigSync } from "@/components/config/config-sync"
import { MachineUsage } from "@/components/usage/usage-page"
import { MachineEnvironment } from "@/components/environment/environment-page"
import { MachineFiles } from "@/components/files/file-list"
import { MachineTerminals } from "@/components/terminal/terminal-list"
import { MachineTunnels } from "@/components/tunnels/tunnel-list"
import { MachineRecordings } from "@/components/recordings/recording-list"
import { MachineServices } from "@/components/services/machine-services"

const views: Record<string, () => React.ReactNode> = {
  "": MachineOverview,
  terminals: MachineTerminals,
  tunnels: MachineTunnels,
  services: MachineServices,
  files: MachineFiles,
  environment: MachineEnvironment,
  config: MachineConfigSync,
  usage: MachineUsage,
  logs: MachineLogs,
  recordings: MachineRecordings,
}

const usePathTab = () => usePathname().split("/")[3] // /machines/<id>/<tab>
/** The tab of the page being opened: in the browser the route's own segment follows a moment later. */
const useOpenTab = typeof window === "undefined" ? useSelectedLayoutSegment : usePathTab

/**
 * A machine tab's view. Without `tab` it takes the open tab from the route, which the prerendered
 * shell knows before the server has read the tab parameter.
 */
export function MachineTabView({ tab }: { tab?: string }) {
  const segment = useOpenTab()
  const View = views[tab ?? segment ?? ""]
  return View ? <View /> : null
}
