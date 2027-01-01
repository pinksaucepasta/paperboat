"use client"

import { EnvNamesSwitch } from "@/components/environment/env-names-switch"
import { EnvPasswordSettings } from "@/components/environment/env-password-settings"
import { EnvTeamAccess } from "@/components/environment/env-team-access"
import { KeptPart } from "@/components/kept"
import { useWorkspace } from "@/lib/api"

/** Whether there is a team is known with the list of workspaces: until then as high as it was. */
function KeptTeamAccess() {
  const known = useWorkspace() !== undefined
  return (
    <KeptPart name="team" className="gap-10">
      {known ? <EnvTeamAccess /> : undefined}
    </KeptPart>
  )
}

export function EnvSettings() {
  return (
    <div className="flex flex-col gap-10">
      <EnvPasswordSettings />
      <KeptTeamAccess />
      <EnvNamesSwitch />
    </div>
  )
}
