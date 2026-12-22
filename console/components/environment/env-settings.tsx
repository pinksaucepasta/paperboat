"use client"

import { EnvNamesSwitch } from "@/components/environment/env-names-switch"
import { EnvPasswordSettings } from "@/components/environment/env-password-settings"
import { EnvTeamAccess } from "@/components/environment/env-team-access"

export function EnvSettings() {
  return (
    <div className="flex flex-col gap-10">
      <EnvPasswordSettings />
      <EnvTeamAccess />
      <EnvNamesSwitch />
    </div>
  )
}
