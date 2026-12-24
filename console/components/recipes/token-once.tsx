"use client"

import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { installCommand, installerOf, type Installer } from "@/lib/enrollment"
import { CommandBlock } from "@/components/command-block"
import { SecretOnce } from "@/components/secret-once"
import { SectionHeading } from "@/components/section"
import { Button } from "@/components/ui/button"

/** The install lines for a recipe's token; `installer` is the server's (client configuration). */
export const installLines = ({ url, variables }: Installer, token: string) => ({
  posix: installCommand({ url, variables: [...variables, ["PB_RECIPE", token]] }, "posix"),
  windows: installCommand({ url, variables: [...variables, ["PB_RECIPE", token]] }, "powershell"),
  actions: `- run: ${installCommand({ url, variables }, "posix")}\n  env: { PB_RECIPE: "\${{ secrets.PB_RECIPE }}" }`,
})

/** A recipe's token, shown once with the lines that install a machine from it. */
export function TokenOnce({ token, onDone }: { token: string; onDone: () => void }) {
  const config = useApiQuery(clientConfigQuery).data
  const lines = config ? installLines(installerOf(config), token) : undefined
  return (
    <div className="flex flex-col gap-4">
      <SectionHeading title="Token" />
      <SecretOnce secret={token} />
      {lines && (
        <div className="flex flex-col gap-3 border-t border-divider pt-4">
          <span className="text-sm text-muted-foreground">Install on Linux or macOS</span>
          <CommandBlock command={lines.posix} />
          <span className="text-sm text-muted-foreground">Install on Windows</span>
          <CommandBlock command={lines.windows} />
          <details className="text-sm text-muted-foreground">
            <summary className="cursor-pointer">GitHub Actions</summary>
            <div className="mt-2 flex flex-col gap-2">
              <span>Save the token as the secret PB_RECIPE, then add a step:</span>
              <CommandBlock command={lines.actions} label="Copy step" />
            </div>
          </details>
        </div>
      )}
      <div>
        <Button size="lg" onClick={onDone}>
          I saved it
        </Button>
      </div>
    </div>
  )
}
