"use client"

import { environmentTabs } from "@/lib/sections"
import { CommandBlock } from "@/components/command-block"
import { EnvSettings } from "@/components/environment/env-settings"
import { Variables } from "@/components/environment/env-variables"
import { VaultList } from "@/components/environment/env-vaults"
import { useCurrentMachine } from "@/components/machine-shell"
import { PageTabs } from "@/components/page-tabs"
import { Section } from "@/components/section"

/** The machine page's Environment tab: what that machine gets. */
export function MachineEnvironment() {
  return <Variables machine={useCurrentMachine()} />
}

/**
 * The Environment page's tabs, a route each: Variables (one list, wherever each is set), Vaults (separate sets that
 * only recipes read) and Settings (the password, the recovery code and who in the team has access).
 */
export function EnvironmentPage({ tab }: { tab: "" | "vaults" | "settings" }) {
  return (
    <div className="flex flex-col gap-8">
      <PageTabs
        label="Environment"
        value={tab}
        tabs={environmentTabs.map(({ slug, title }) => ({
          id: slug,
          title,
          href: slug ? `/environment/${slug}` : "/environment",
        }))}
      />
      {tab === "" && (
        <>
          <Variables />
          <Section title="Use them">
            <div className="flex flex-col gap-4 pt-3 text-sm">
              <div className="flex flex-col gap-1.5">
                <span className="text-muted-foreground">Run one command with your variables:</span>
                <CommandBlock command="pb env run -- <command>" />
              </div>
              <div className="flex flex-col gap-1.5">
                <span className="text-muted-foreground">
                  Or add them to your shell: install the hook once, then run{" "}
                  <code className="font-mono text-code text-foreground">pb env load</code> in a new shell.
                </span>
                <CommandBlock command="pb env hook --install" />
              </div>
            </div>
          </Section>
        </>
      )}
      {tab === "vaults" && <VaultList />}
      {tab === "settings" && <EnvSettings />}
    </div>
  )
}
