"use client"

import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect } from "react"
import { DomainList, inUse, plural } from "@/components/domains/domain-list"
import { PanelSection } from "@/components/panel-section"
import { Time } from "@/components/time"
import { managesWorkspace, useApiQuery, useWorkspace } from "@/lib/api"
import { useZone } from "@/lib/dns-zone"
import { domainStatus, stillValid, type Domain } from "@/lib/domains"
import { queryKeys } from "@/lib/query-keys"
import {
  addWorkspaceDomain,
  checkWorkspaceDomain,
  removeWorkspaceDomain,
  workspaceDomainsQuery,
} from "@/lib/workspace-domains"

/** The domains you added, as part of the Network page (the default addresses are listed above it). */
export function WorkspaceDomains() {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const manage = managesWorkspace(workspace)
  const list = useApiQuery({ ...workspaceDomainsQuery(ws), enabled: Boolean(workspace) })
  // The workspace says which domain machine names are shown under; it is read again when its own one changes here.
  const queryClient = useQueryClient()
  const own = list.data?.find((domain) => domain.purpose === "private")
  const ownState = list.data && (own ? `${own.hostname} ${domainStatus(own).label}` : "")
  useEffect(() => {
    if (ownState !== undefined) void queryClient.invalidateQueries({ queryKey: queryKeys.workspaces })
  }, [ownState, queryClient])
  return (
    <DomainList
      title="Your domains"
      domains={{
        manage,
        purposes: ["tunnels", "private"],
        list,
        useZone,
        add: (hostname, purpose) => addWorkspaceDomain(ws, hostname, purpose),
        check: (id) => checkWorkspaceDomain(ws, id),
        remove: (id) => removeWorkspaceDomain(ws, id),
        refresh: () => queryClient.invalidateQueries({ queryKey: ["workspace-domains"] }),
      }}
      empty={
        manage
          ? "Add your own domain once, then use names under it for your tunnels or your machines."
          : "None yet. An owner or admin of the team can add one."
      }
      tunnelDetails={(domain) => <PublicNames domain={domain} />}
    />
  )
}

/** A tunnels domain's certificate, and what uses its names. */
function PublicNames({ domain }: { domain: Domain }) {
  const verified = domain.state === "verified"
  const { state, failure, expires_at } = domain.certificate
  const valid = stillValid(expires_at)
  return (
    <>
      <PanelSection title="Certificate">
        <p className="text-sm text-muted-foreground">
          {failure && valid ? (
            <span className="text-destructive">
              Renewal failed. Works until <Time iso={expires_at!} />. {failure.message}
            </span>
          ) : state === "failed" || (failure && expires_at) ? (
            <span className="text-destructive">{failure?.message ?? "Couldn’t be issued yet."}</span>
          ) : state === "ready" && expires_at ? (
            <>
              Covers {domain.hostname} and every name under it until <Time iso={expires_at} />.
            </>
          ) : verified ? (
            "Being issued for the domain and every name under it."
          ) : (
            "Issued once the domain is verified."
          )}
        </p>
      </PanelSection>

      <PanelSection title="Used by">
        {inUse(domain) ? (
          <ul className="flex flex-col divide-y divide-divider border-y border-divider">
            {domain.used_by.map((use) => (
              <li key={`${use.kind}-${use.id}-${use.hostname}`} className="flex min-h-11 items-center gap-3 text-sm">
                <span className="min-w-0 flex-1 truncate font-mono text-code">{use.hostname}</span>
                <Link
                  href={`/tunnels/${encodeURIComponent(use.id)}`}
                  className="truncate text-muted-foreground hover:text-foreground"
                >
                  Tunnel {use.name}
                </Link>
              </li>
            ))}
            {domain.used_by_others > 0 && (
              <li className="flex min-h-11 items-center text-sm text-muted-foreground">
                {domain.used_by.length ? "and " : ""}
                {plural(domain.used_by_others, "other", "others")} you can’t see
              </li>
            )}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">
            {verified ? (
              <>
                Use names like <span className="font-mono text-code text-foreground">app.{domain.hostname}</span> in a
                tunnel’s address.
              </>
            ) : (
              "Tunnels can use names under it once it’s verified."
            )}
          </p>
        )}
      </PanelSection>
    </>
  )
}
