"use client"

import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { CopyRow } from "@/components/copy-button"
import { Section } from "@/components/section"
import { Skeleton } from "@/components/ui/skeleton"

/** Your default addresses, from the server's configuration: where machines, previews and tunnels are opened. */
export function Addresses() {
  const config = useApiQuery(clientConfigQuery).data
  const rows = [
    { label: "Machine names", kind: "Private", example: "homelab", domain: config?.local_access_base_domain },
    { label: "Preview addresses", kind: "Public", example: "my-app", domain: config?.preview_base_domain },
    { label: "Tunnel addresses", kind: "Public", example: "my-api", domain: config?.tunnel_base_domain },
  ]
  return (
    <Section title="Default addresses">
      {rows.map(({ label, kind, example, domain }) => (
        <div
          key={label}
          className="flex min-h-14 flex-col justify-center gap-1 border-b border-divider py-2 text-sm sm:flex-row sm:items-center sm:gap-6"
        >
          <div className="flex min-w-0 flex-col sm:w-1/2">
            <span>{label}</span>
            <span className="truncate text-muted-foreground">
              {kind}
              {domain && (
                <>
                  :{" "}
                  <span className="font-mono text-code">
                    {example}.{domain}
                  </span>
                </>
              )}
            </span>
          </div>
          <div className="min-w-0 sm:w-1/2">
            {domain === undefined ? (
              <Skeleton className="my-1.5 h-4 w-40" />
            ) : (
              domain && <CopyRow value={domain} className="-ml-2.5 font-mono text-code sm:ml-0" />
            )}
          </div>
        </div>
      ))}
    </Section>
  )
}
