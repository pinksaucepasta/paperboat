"use client"

import { api, type Data } from "@/lib/api"
import { scopeQuery, type scopeOf, type Server } from "@/lib/network"

// One node, several accounts and teams (`/v1/selfhost/...`): one that has it hands out a code, and whoever uses the code
// has the node among their own like any other.

export type ShareCode = Data<"/v1/selfhost/servers/{serverID}/share-code", "post">
export type ShareOffer = Data<"/v1/selfhost/share-codes/inspect", "post">
type Scope = ReturnType<typeof scopeOf>

const post = (body: object) => ({
  method: "POST",
  headers: { "content-type": "application/json" },
  body: JSON.stringify(body),
})

export const createShareCode = (scope: Scope, id: string) =>
  api<ShareCode>(`selfhost/servers/${encodeURIComponent(id)}/share-code?${scopeQuery(scope)}`, post({}))
export const inspectShareCode = (scope: Scope, code: string) =>
  api<ShareOffer>(`selfhost/share-codes/inspect?${scopeQuery(scope)}`, post({ code }))
/** `region` is one of this workspace's own; where the others have the node nobody is told. */
export const acceptShareCode = (scope: Scope, code: string, region: string) =>
  api<Server>(`selfhost/shared-servers?${scopeQuery(scope)}`, post({ code, region }))
