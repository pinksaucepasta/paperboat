"use client"

import { Page, Tabbed } from "@/components/page"
import { Emergency } from "@/components/settings/emergency"
import { GitHubApp } from "@/components/settings/github-app"
import { Maintenance } from "@/components/settings/maintenance"
import { MyPasskeys, MySignIn } from "@/components/settings/my-sign-in"
import { Operators } from "@/components/settings/operators"
import { Plans } from "@/components/settings/plans"
import { PrivateDomains } from "@/components/settings/private-domains"
import { Server } from "@/components/settings/server"
import { SignIn } from "@/components/settings/sign-in"
import { UpdatesSettings } from "@/components/updates/updates"
import { useCan, useFeature } from "@/lib/api"
import { useTab } from "@/lib/url-state"

const titles = {
  operators: "Operators",
  "sign-in": "Sign-in",
  github: "GitHub",
  updates: "Updates",
  server: "Server",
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
  // A server with its own accounts sets its sign-in rules here.
  const own = useFeature("own_accounts")
  const publishes = useFeature("releases")
  const tabs = [
    ...(admin ? (["operators"] as const) : []),
    ...(admin && own ? (["sign-in", "github"] as const) : []),
    ...(operate && !publishes ? (["updates"] as const) : []),
    ...(admin ? (["server"] as const) : []),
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
        tabs={tabs.map((id) => ({ id, title: (own && ownTitles[id]) || titles[id] }))}
      >
        {tab === "operators" ? (
          <Operators />
        ) : tab === "sign-in" ? (
          <SignIn />
        ) : tab === "github" ? (
          <GitHubApp />
        ) : tab === "updates" ? (
          <UpdatesSettings />
        ) : tab === "server" ? (
          <Server />
        ) : tab === "domains" ? (
          <PrivateDomains />
        ) : tab === "plans" ? (
          <Plans />
        ) : tab === "me" ? (
          <>
            <MySignIn />
            <MyPasskeys />
          </>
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
