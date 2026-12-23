"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, apiAction, type Data } from "@/lib/api"

// One node, several accounts (`/v1/selfhost/...`): the account that added it hands out a code, and each other account
// has it as a region of its own, with its own switches.

export type NodeUser = Data<"/v1/selfhost/servers/{serverID}/accounts">[number]
export type SharedNode = Data<"/v1/selfhost/shared-servers">[number]
export type ShareCode = Data<"/v1/selfhost/servers/{serverID}/share-code", "post">
export type ShareOffer = Data<"/v1/selfhost/share-codes/inspect", "post">
export type SharedNodeChange = { tunnels?: boolean; relay?: boolean; region_name?: string }

const server = (id: string) => `selfhost/servers/${encodeURIComponent(id)}`
const shared = (id: string) => `selfhost/shared-servers/${encodeURIComponent(id)}`
const json = (method: string, body: object) => ({ method, headers: { "content-type": "application/json" }, body: JSON.stringify(body) })

export const nodeUsersQuery = (id: string) =>
  queryOptions({
    queryKey: ["selfhost", "node-users", id],
    queryFn: ({ signal }) => api<NodeUser[]>(`${server(id)}/accounts`, { signal }),
  })

export const sharedNodesQuery = queryOptions({
  queryKey: ["selfhost", "shared-nodes"],
  queryFn: ({ signal }) => api<SharedNode[]>("selfhost/shared-servers", { signal }),
  refetchInterval: 15_000,
})

export const createShareCode = (id: string) => api<ShareCode>(`${server(id)}/share-code`, json("POST", {}))
export const endNodeUse = (id: string, account: string) => apiAction(`${server(id)}/accounts/${encodeURIComponent(account)}`, { method: "DELETE" })
export const inspectShareCode = (code: string) => api<ShareOffer>("selfhost/share-codes/inspect", json("POST", { code }))
export const acceptShareCode = (code: string) => api<SharedNode>("selfhost/shared-servers", json("POST", { code }))
export const changeSharedNode = (id: string, change: SharedNodeChange) => api<SharedNode>(shared(id), json("PATCH", change))
export const stopUsingNode = (id: string) => apiAction(shared(id), { method: "DELETE" })
