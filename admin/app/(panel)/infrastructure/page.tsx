"use client"

import { ManagedNodes } from "@/components/infra/managed-nodes"
import { RegionsTab } from "@/components/infra/regions"
import { NodeNotices } from "@/components/node-notices"
import { Health } from "@/components/infra/runtime"
import { SelfhostTab } from "@/components/infra/selfhost"
import { ServerNodesTab } from "@/components/infra/server-nodes"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useTab } from "@/lib/url-state"

export default function NodesPage() {
  const [view, setView] = useTab(["managed", "selfhost", "servers", "regions", "relays", "tunnels"])
  return (
    <Page title="Nodes">
      <Tabbed
        label="Nodes"
        value={view}
        onChange={setView}
        tabs={[
          ["managed", "Managed nodes"],
          ["selfhost", "Self-hosted"],
          ["servers", "Server nodes"],
          ["regions", "Regions"],
          ["relays", "Relay health"],
          ["tunnels", "Tunnels"],
        ]}
      >
        {view === "managed" && (
          <>
            <ManagedNodes />
            <NodeNotices />
          </>
        )}
        {view === "selfhost" && <SelfhostTab />}
        {view === "servers" && <ServerNodesTab />}
        {view === "regions" && <RegionsTab />}
        {view === "relays" && <Health kind="relay" />}
        {view === "tunnels" && <Health kind="tunnel" />}
      </Tabbed>
    </Page>
  )
}
