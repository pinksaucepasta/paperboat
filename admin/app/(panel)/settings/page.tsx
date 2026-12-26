"use client"

import dynamic from "next/dynamic"
import { Page, Tabbed } from "@/components/page"
import { Operators } from "@/components/settings/operators"
import { Skeleton } from "@/components/ui/skeleton"
import { useCan, useFeature } from "@/lib/api"
import { orReload } from "@/lib/load-later"
import { useTab } from "@/lib/url-state"

// The first tab comes with the page, each other one when the pointer reaches it.
const loadEmergency = () => import("@/components/settings/emergency").then((m) => m.Emergency)
const Emergency = dynamic(orReload(loadEmergency), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadMaintenance = () => import("@/components/settings/maintenance").then((m) => m.Maintenance)
const Maintenance = dynamic(orReload(loadMaintenance), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadMySignIn = () => import("@/components/settings/my-sign-in").then((m) => m.MySignIn)
const MySignIn = dynamic(orReload(loadMySignIn), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadPrivateDomains = () => import("@/components/settings/private-domains").then((m) => m.PrivateDomains)
const PrivateDomains = dynamic(orReload(loadPrivateDomains), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadPlans = () => import("@/components/settings/plans").then((m) => m.Plans)
const Plans = dynamic(orReload(loadPlans), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadSettingsFile = () => import("@/components/settings/settings-file").then((m) => m.SettingsFile)
const SettingsFile = dynamic(orReload(loadSettingsFile), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadGitHub = () => import("@/components/settings/github-app").then((m) => m.GitHubApp)
const GitHubApp = dynamic(orReload(loadGitHub), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadSignIn = () => import("@/components/settings/sign-in").then((m) => m.SignIn)
const SignIn = dynamic(orReload(loadSignIn), { loading: () => <Skeleton className="h-24 w-full" /> })

const loadUpdates = () => import("@/components/updates/updates").then((m) => m.UpdatesSettings)
const Updates = dynamic(orReload(loadUpdates), { loading: () => <Skeleton className="h-24 w-full" /> })

const ahead = {
  updates: loadUpdates,
  "sign-in": loadSignIn,
  github: loadGitHub,
  file: loadSettingsFile,
  domains: loadPrivateDomains,
  plans: loadPlans,
  me: loadMySignIn,
  emergency: () => Promise.all([loadMaintenance(), loadEmergency()]),
}

const titles = {
  operators: "Operators",
  "sign-in": "Sign-in",
  github: "GitHub",
  updates: "Updates",
  file: "Settings file",
  domains: "Domains",
  plans: "Plans",
  me: "My sign-in",
  emergency: "Emergency",
}

/** A self-hosted server has admins only. */
const ownTitles: Partial<Record<keyof typeof titles, string>> = { operators: "Admins" }

export default function SettingsPage() {
  const admin = useCan("admin")
  const operate = useCan("operate")
  const billing = useCan("billing")
  // A server with its own accounts sets its sign-in rules here and keeps the rest in its settings file.
  const own = useFeature("own_accounts")
  const publishes = useFeature("releases")
  const tabs = [
    ...(admin ? (["operators"] as const) : []),
    ...(admin && own ? (["sign-in", "github"] as const) : []),
    ...(operate && !publishes ? (["updates"] as const) : []),
    ...(admin && own ? (["file"] as const) : []),
    ...(operate ? (["domains"] as const) : []),
    ...(billing ? (["plans"] as const) : []),
    "me" as const,
    ...(admin ? (["emergency"] as const) : []),
  ]
  const [tab, setTab] = useTab(tabs)
  return (
    <Page title="Settings">
      <Tabbed
        label="Settings"
        value={tab}
        onChange={setTab}
        ahead={ahead}
        tabs={tabs.map((id) => ({ id, title: (own && ownTitles[id]) || titles[id] }))}
      >
        {tab === "operators" ? (
          <Operators />
        ) : tab === "sign-in" ? (
          <SignIn />
        ) : tab === "github" ? (
          <GitHubApp />
        ) : tab === "updates" ? (
          <Updates />
        ) : tab === "file" ? (
          <SettingsFile />
        ) : tab === "domains" ? (
          <PrivateDomains />
        ) : tab === "plans" ? (
          <Plans />
        ) : tab === "me" ? (
          <MySignIn />
        ) : (
          <>
            <Maintenance />
            <Emergency />
          </>
        )}
      </Tabbed>
    </Page>
  )
}
