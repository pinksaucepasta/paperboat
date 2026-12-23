"use client"

import { useMemo } from "react"
import { ListToolbar } from "@/components/list-toolbar"
import { MachinesTable } from "@/components/machines-table"
import { Page } from "@/components/page"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

export default function MachinesPage() {
  const [typed, setQ, q] = useUrlSearch("q")
  const [state, setState] = useUrlParam("state")
  const [platform, setPlatform] = useUrlParam("platform")
  const [stale, setStale] = useUrlParam("stale")
  const filters = useMemo(() => ({ q, state, platform, stale }), [q, state, platform, stale])
  const list = useCursorList<Data<"/v1/admin/machines">>("/v1/admin/machines", filters)
  return (
    <Page title="Machines">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ placeholder: "Id, name or owner", value: typed, onChange: setQ }}
          filters={[
            { key: "state", label: "State", value: state, onChange: (v) => setState(v ?? ""), options: { online: "Online", offline: "Offline", pending: "Pending", disconnected: "Disconnected", revoked: "Revoked" } },
            { key: "platform", label: "Platform", value: platform, onChange: (v) => setPlatform(v ?? ""), options: { linux: "Linux", darwin: "macOS", windows: "Windows" } },
            { key: "freshness", label: "Freshness", value: stale, onChange: (v) => setStale(v ?? ""), options: { false: "Recent", true: "Stale" } },
          ]}
        />
        <MachinesTable list={list} empty="No machines match." />
      </div>
    </Page>
  )
}
