"use client"

import { useMemo } from "react"
import { ListToolbar } from "@/components/list-toolbar"
import { MachinesTable } from "@/components/machines-table"
import { Page } from "@/components/page"
import type { Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam } from "@/lib/url-state"

export default function MachinesPage() {
  const [q, setQ] = useUrlParam("q")
  const [state, setState] = useUrlParam("state")
  const [platform, setPlatform] = useUrlParam("platform")
  const [stale, setStale] = useUrlParam("stale")
  const filters = useMemo(() => ({ q, state, platform, stale }), [q, state, platform, stale])
  const list = useCursorList<Data<"/v1/admin/machines">>("/v1/admin/machines", filters)
  return (
    <Page title="Machines">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ label: "Search machines", placeholder: "Id, name or owner", value: q, onChange: setQ }}
          filters={[
            { label: "State", value: state, onChange: setState, options: [["online", "Online"], ["offline", "Offline"], ["pending", "Pending"], ["disconnected", "Disconnected"], ["revoked", "Revoked"]] },
            { label: "Platform", value: platform, onChange: setPlatform, options: [["linux", "Linux"], ["darwin", "macOS"], ["windows", "Windows"]] },
            { label: "Freshness", value: stale, onChange: setStale, options: [["false", "Recent"], ["true", "Stale"]] },
          ]}
        />
        <MachinesTable list={list} empty="No machines match." />
      </div>
    </Page>
  )
}
