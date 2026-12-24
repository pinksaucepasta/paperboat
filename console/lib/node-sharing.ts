"use client"

import { api, type Data } from "@/lib/api"

// One node, several accounts (`/v1/selfhost/...`): an account that has it hands out a code, and the account that uses
// the code has the node among its servers like any other.

export type ShareCode = Data<"/v1/selfhost/servers/{serverID}/share-code", "post">
export type ShareOffer = Data<"/v1/selfhost/share-codes/inspect", "post">

const json = (method: string, body: object) => ({ method, headers: { "content-type": "application/json" }, body: JSON.stringify(body) })

export const createShareCode = (id: string) => api<ShareCode>(`selfhost/servers/${encodeURIComponent(id)}/share-code`, json("POST", {}))
export const inspectShareCode = (code: string) => api<ShareOffer>("selfhost/share-codes/inspect", json("POST", { code }))
export const acceptShareCode = (code: string) => api<unknown>("selfhost/shared-servers", json("POST", { code }))
