"use client"

import Link from "next/link"
import { useOperator } from "@/lib/api"
import { cn } from "@/lib/utils"

const linkClass = "rounded-sm underline-offset-2 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"

export const userHref = (id: string) => `/users/${encodeURIComponent(id)}`
export const teamHref = (id: string) => `/teams/${encodeURIComponent(id)}`
export const machineHref = (id: string) => `/machines/${encodeURIComponent(id)}`

/** A billing workspace's owner: `personal:<account>` or `team:<team>`; anything else is found on the billing page. */
export function workspaceHref(id: string): string {
  const [, scope, owner] = /^(personal|team):(.+)$/.exec(id) ?? []
  return scope === "personal" ? userHref(owner) : scope === "team" ? teamHref(owner) : `/billing?workspace=${encodeURIComponent(id)}`
}

/** The audit log narrowed to one record; only admins may read it. */
export function AuditLink({ id }: { id: string }) {
  if (useOperator()?.role !== "admin") return null
  return (
    <Link href={`/audit?resource_id=${encodeURIComponent(id)}`} className={cn(linkClass, "underline")}>
      Audit log
    </Link>
  )
}

/** A link to a record from its id (shown) or from a label. */
export function RecordLink({ href, mono, children }: { href: string; mono?: boolean; children: React.ReactNode }) {
  return (
    <Link href={href} className={cn(linkClass, mono ? "font-mono text-xs" : "font-medium")}>
      {children}
    </Link>
  )
}
