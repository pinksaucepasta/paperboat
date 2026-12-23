"use client"

import { Page } from "@/components/page"
import { MainServers } from "@/components/regions/main-servers"
import { InstallationMachines } from "@/components/servers/machines"
import { useFeature } from "@/lib/api"

export default function ServersPage() {
  // An installation with several server machines also manages them here.
  const several = useFeature("server_nodes")
  return (
    <Page title="Main servers">
      <InstallationMachines />
      {several && <MainServers />}
    </Page>
  )
}
