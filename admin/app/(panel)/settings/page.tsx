"use client"

import { Page, Tabbed } from "@/components/page"
import { Emergency } from "@/components/settings/emergency"
import { Maintenance } from "@/components/settings/maintenance"
import { MySignIn } from "@/components/settings/my-sign-in"
import { Operators } from "@/components/settings/operators"
import { Plans } from "@/components/settings/plans"
import { SettingsFile } from "@/components/settings/settings-file"
import { SignIn } from "@/components/settings/sign-in"
import { useCan, useFeature } from "@/lib/api"
import { useTab } from "@/lib/url-state"

const titles = { operators: "Operators", "sign-in": "Sign-in", file: "Settings file", plans: "Plans", me: "My sign-in", emergency: "Emergency" }

export default function SettingsPage() {
  const admin = useCan("admin")
  const billing = useCan("billing")
  // A server with its own accounts sets its sign-in rules here and keeps the rest in its settings file.
  const own = useFeature("own_accounts")
  const tabs = [...(admin ? (["operators"] as const) : []), ...(admin && own ? (["sign-in", "file"] as const) : []), ...(billing ? (["plans"] as const) : []), "me" as const, ...(admin ? (["emergency"] as const) : [])]
  const [tab, setTab] = useTab(tabs)
  return (
    <Page title="Settings">
      <Tabbed label="Settings" value={tab} onChange={setTab} tabs={tabs.map((id) => ({ id, title: id === "emergency" && own ? "Maintenance" : titles[id] }))}>
        {tab === "operators" ? <Operators /> : tab === "sign-in" ? <SignIn /> : tab === "file" ? <SettingsFile /> : tab === "plans" ? <Plans /> : tab === "me" ? <MySignIn /> : (
          <>
            <Maintenance />
            <Emergency />
          </>
        )}
      </Tabbed>
    </Page>
  )
}
