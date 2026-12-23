"use client"

import { Panel } from "@/components/page"
import { Time } from "@/components/time"
import { useApiQuery, type Data } from "@/lib/api"

/** What the server says about our own nodes' versions: outdated, below the minimum, an update that finished or failed. */
export function NodeNotices() {
  const notices = useApiQuery<Data<"/v1/admin/node-notices">>(["admin-notices"], "/v1/admin/node-notices", 300_000).data?.notices ?? []
  if (notices.length === 0) return null
  return (
    <Panel title="Updates">
      <ul className="max-h-96 divide-y divide-divider overflow-y-auto border-y border-divider text-sm">
        {notices.map((notice) => (
          <li key={notice.id} className="flex gap-3 py-2.5">
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="font-medium">{notice.title}</span>
              <span className="text-muted-foreground">{notice.body}</span>
            </span>
            <span className="shrink-0 text-xs text-muted-foreground"><Time iso={notice.sent_at} relative /></span>
          </li>
        ))}
      </ul>
    </Panel>
  )
}
