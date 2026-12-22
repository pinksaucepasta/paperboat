"use client"

import { BreakGlass } from "@/components/breakglass"
import { Keys } from "@/components/infra/keys"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useOperator } from "@/lib/api"
import { useTab } from "@/lib/url-state"

export default function KeysPage() {
  const [view, setView] = useTab(["keys", "breakglass"])
  const admin = useOperator()?.role === "admin"
  return (
    <Page title="Keys">
      <Tabbed label="Keys" value={view} onChange={setView} tabs={[["keys", "Signing and usage keys"], ["breakglass", "Break glass"]]}>
        {!admin ? <p className="py-12 text-center text-sm text-muted-foreground">Admins only.</p> : view === "keys" ? <Keys /> : <BreakGlass />}
      </Tabbed>
    </Page>
  )
}
