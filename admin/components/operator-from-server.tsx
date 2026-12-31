"use client"

import { useQueryClient } from "@tanstack/react-query"
import { usePathname } from "next/navigation"
import { useMemo, useState } from "react"
import { operatorQuery, type Operator } from "@/lib/api"
import { CountsFromCookie, type Count } from "@/lib/last-count"
import type { Read } from "@/lib/server/operator"
import { ServerNow } from "@/lib/use-time-format"

/** What the server read for this page load (app/(panel)/layout.tsx), so that its HTML is already the page the operator gets. */
export function OperatorFromServer({
  operator,
  counts: read,
  reads = [],
  now,
  children,
}: {
  operator?: Operator
  counts: [string, Count][]
  reads?: Read[]
  now: number
  children: React.ReactNode
}) {
  const client = useQueryClient()
  const path = usePathname()
  const [counts] = useState(() => {
    if (operator && !client.getQueryData(operatorQuery.key)) client.setQueryData(operatorQuery.key, operator)
    for (const { key, data } of reads) if (!client.getQueryData(key)) client.setQueryData(key, data)
    return new Map(read)
  })
  const known = useMemo(() => ({ counts, path }), [counts, path])
  return (
    <CountsFromCookie value={known}>
      <ServerNow value={now}>{children}</ServerNow>
    </CountsFromCookie>
  )
}
