"use client"

import { useEffect } from "react"
import { meQuery, useApiQuery } from "@/lib/api"
import { useWorkspaceId } from "@/lib/workspace"
import type { SearchType } from "@/lib/search"

/** Something a person opened lately: enough to name it and open it again. */
export type Recent = { type: SearchType; id: string; name: string; href: string; detail?: string }

const max = 8
/** Per account and workspace, in this browser only: another account signing in here starts empty. */
const key = (account: string, workspace: string) => `pb-recents:${account}:${workspace}`

const isRecent = (value: unknown): value is Recent => {
  const item = value as Recent | null
  // Only this site's own paths: storage is not a place links are taken from.
  return typeof item?.id === "string" && typeof item.name === "string" && /^\/[a-z]/.test(item.href ?? "")
}

export function readRecents(account: string, workspace: string): Recent[] {
  try {
    const value = JSON.parse(localStorage.getItem(key(account, workspace)) ?? "[]")
    return Array.isArray(value) ? value.filter(isRecent).slice(0, max) : []
  } catch {
    return []
  }
}

function remember(account: string, workspace: string, item: Recent) {
  try {
    const rest = readRecents(account, workspace).filter((recent) => recent.href !== item.href)
    localStorage.setItem(key(account, workspace), JSON.stringify([item, ...rest].slice(0, max)))
  } catch {
    // Storage unavailable: search opens without recent items.
  }
}

/** On the page of one thing: puts it first among the recent items in search, under its current name. */
export function useRemember(item: Recent | undefined) {
  const account = useApiQuery(meQuery).data?.id
  const workspace = useWorkspaceId()
  const text = item && JSON.stringify(item)
  useEffect(() => {
    if (account && text) remember(account, workspace, JSON.parse(text) as Recent)
  }, [account, workspace, text])
}
