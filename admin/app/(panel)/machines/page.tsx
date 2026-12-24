"use client"

import { MachinesList } from "@/components/customers/machines"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

export default function MachinesPage() {
  const [typed, setQ, q] = useUrlSearch("q")
  const [state, setState] = useUrlParam("state")
  const [platform, setPlatform] = useUrlParam("platform")
  const [version, setVersion] = useUrlParam("version")
  const [update, setUpdate] = useUrlParam("update")
  const filters = { q, state, platform, version, update }
  return (
    <Page title="Machines">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ value: typed, onChange: setQ, placeholder: "Search by machine or owner" }}
          filters={[
            {
              key: "state",
              label: "State",
              value: state || undefined,
              onChange: (v) => setState(v ?? ""),
              options: { online: "Online", offline: "Offline", removed: "Removed" },
            },
            {
              key: "platform",
              label: "System",
              value: platform || undefined,
              onChange: (v) => setPlatform(v ?? ""),
              options: { linux: "Linux", darwin: "macOS", windows: "Windows" },
            },
            {
              key: "update",
              label: "Update",
              value: update || undefined,
              onChange: (v) => setUpdate(v ?? ""),
              options: { failed: "Did not work" },
            },
            // Only offered from the Releases page, which links here with a version.
            {
              key: "version",
              label: "Version",
              value: version || undefined,
              onChange: (v) => setVersion(v ?? ""),
              options: {},
            },
          ]}
        />
        <MachinesList
          filters={filters}
          empty={Object.values(filters).some(Boolean) ? "No machines match." : "No machines yet."}
        />
      </div>
    </Page>
  )
}
