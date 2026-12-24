"use client"

import dynamic from "next/dynamic"
import { Page, Tabbed } from "@/components/page"
import { Operators } from "@/components/settings/operators"
import { Skeleton } from "@/components/ui/skeleton"
import { useCan, useFeature } from "@/lib/api"
import { useTab } from "@/lib/url-state"

// The first tab comes with the page, each other one when it is opened.
const Emergency = dynamic(() => import("@/components/settings/emergency").then((m) => m.Emergency), { loading: () => <Skeleton className="h-24 w-full" /> })
const Maintenance = dynamic(() => import("@/components/settings/maintenance").then((m) => m.Maintenance), { loading: () => <Skeleton className="h-24 w-full" /> })
const MySignIn = dynamic(() => import("@/components/settings/my-sign-in").then((m) => m.MySignIn), { loading: () => <Skeleton className="h-24 w-full" /> })
const Plans = dynamic(() => import("@/components/settings/plans").then((m) => m.Plans), { loading: () => <Skeleton className="h-24 w-full" /> })
const SettingsFile = dynamic(() => import("@/components/settings/settings-file").then((m) => m.SettingsFile), { loading: () => <Skeleton className="h-24 w-full" /> })
const SignIn = dynamic(() => import("@/components/settings/sign-in").then((m) => m.SignIn), { loading: () => <Skeleton className="h-24 w-full" /> })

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
