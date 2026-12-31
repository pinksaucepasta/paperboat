"use client"

import { useSyncExternalStore } from "react"
import { api, ApiError, type Data } from "@/lib/api"

/*
 * The browser vault's cryptography is the CLI's own Go code (cli/cmd/environmentvault-wasm) in a worker, and the vault
 * keys exist only there. Once opened, the vault stays open in this browser until it is locked or the person signs out:
 * the worker seals the keys with a key no script can read out, this module keeps the sealed text, and the first use
 * after a page load opens the vault again. Removing that text and ending the worker is the lock, in every tab.
 * Nothing here returns a variable's value: the module can seal one, never show one.
 */

/** `refused`: a wrong password or recovery code, which the person can solve. */
type Reply = { data?: unknown; error?: string; locked?: boolean; refused?: boolean }
type Answer = { reply: Reply; kept?: string }
type Waiting = { resolve: (answer: Answer) => void; reject: (error: Error) => void }

/** The sealed keys (app/layout.tsx looks for them too), when they were last used, and the minutes they may lie unused. */
const keptKey = "pb-vault"
const usedKey = "pb-vault-used"
const lockAfterKey = "pb-vault-lock-after"

let worker: Worker | undefined
let open = false
let opening: Promise<void> | undefined
let used = 0
let listening = false
let sequence = 0
const waiting = new Map<number, Waiting>()
const listeners = new Set<() => void>()

/** Storage may be missing or refused (private windows): the vault is then open for as long as the page is. */
function read(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}
function write(key: string, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(key)
    else localStorage.setItem(key, value)
  } catch {
    // Kept in this page only.
  }
}

function notify() {
  listeners.forEach((listener) => listener())
}

export function subscribeVaultLock(listener: () => void) {
  listen()
  listeners.add(listener)
  return () => listeners.delete(listener)
}

/** Minutes without use after which the vault locks by itself; 0 is never. A setting of this browser. */
export const vaultLockAfter = () => Math.max(0, Number(read(lockAfterKey)) || 0)
export const useVaultLockAfter = () => useSyncExternalStore(subscribeVaultLock, vaultLockAfter, () => 0)
export function setVaultLockAfter(minutes: number) {
  noteUse(true)
  write(lockAfterKey, minutes ? String(minutes) : null)
  notify()
}

function expired() {
  const minutes = vaultLockAfter()
  return minutes > 0 && Date.now() - Math.max(used, Number(read(usedKey)) || 0) > minutes * 60_000
}

export const vaultUnlocked = () => (open || read(keptKey) !== null) && !expired()

/** Any use of the console counts, in any tab. */
function noteUse(now = false) {
  if (!now && Date.now() - used < 10_000) return
  if (expired()) return lockVault()
  used = Date.now()
  if (vaultLockAfter() || now) write(usedKey, String(used))
}

/** Ends the worker and its memory; pending calls fail. What is kept opens the vault again at its next use. */
function drop() {
  worker?.terminate()
  worker = undefined
  open = false
  opening = undefined
  waiting.forEach(({ reject }) => reject(new Error("Your variables were locked.")))
  waiting.clear()
}

/** Locks the variables, the recordings and the names of stored files, in every tab. */
export function lockVault() {
  const was = open || read(keptKey) !== null
  drop()
  write(keptKey, null)
  if (typeof document !== "undefined") delete document.documentElement.dataset.vault
  if (was) notify()
}

function listen() {
  if (listening || typeof window === "undefined") return
  listening = true
  window.addEventListener("storage", (event) => {
    // Another tab locked the vault, opened it, or changed its password.
    if (event.key === keptKey) {
      if (event.newValue === null) lockVault()
      else drop()
    }
    if (event.key === keptKey || event.key === lockAfterKey || event.key === null) notify()
  })
  window.addEventListener("pagehide", drop)
  // Back from the back-forward cache: it may have been locked meanwhile.
  window.addEventListener("pageshow", (event) => event.persisted && notify())
  window.addEventListener("pointerdown", () => noteUse(), { capture: true, passive: true })
  window.addEventListener("keydown", () => noteUse(), { capture: true, passive: true })
  const check = () => expired() && lockVault()
  setInterval(check, 15_000)
  check()
}

function start(): Worker {
  if (worker) return worker
  listen()
  const next = new Worker(`/environment-vault/worker.js?v=${process.env.NEXT_PUBLIC_VAULT_VERSION}`, {
    name: "paperboat-environment-vault",
  })
  next.onmessage = ({ data }: MessageEvent<{ id: number; reply: string; kept?: string }>) => {
    const call = waiting.get(data.id)
    waiting.delete(data.id)
    if (call) call.resolve({ reply: JSON.parse(data.reply) as Reply, kept: data.kept })
  }
  next.onerror = () => {
    waiting.forEach(({ reject }) => reject(new Error("Encryption could not load. Reload the page.")))
    waiting.clear()
    worker = undefined
    open = false
  }
  worker = next
  return next
}

function ask(message: Record<string, unknown>): Promise<Answer> {
  const target = start()
  const id = ++sequence
  return new Promise<Answer>((resolve, reject) => {
    waiting.set(id, { resolve, reject })
    target.postMessage({ id, ...message })
  })
}

/** Opens the vault with the kept keys, if they are still this account's current vault's; else it is locked. */
async function reopen(): Promise<void> {
  const { vault } = await api<Data<"/v1/environment-vault">>("environment-vault?workspace=personal")
  const kept = read(keptKey)
  if (kept === null) return
  const { reply } = vault ? await ask({ vault, kept }) : { reply: { error: "There is no vault." } }
  if (reply.error) {
    lockVault()
    throw new Error("Your variables are locked. Unlock them and try again.")
  }
  open = true
}

/** One vault operation. Unlocking, or committing a published change, opens the vault and keeps it open. */
export async function vaultCrypto<T>(request: { action: string } & Record<string, unknown>): Promise<T> {
  const opens = ["unlock", "passkey-unlock", "commit"].includes(request.action)
  if (expired()) lockVault()
  if (!open && !opens && read(keptKey) !== null) {
    opening ??= reopen().finally(() => (opening = undefined))
    await opening
  }
  const { reply, kept } = await ask({ request: JSON.stringify(request), ...(opens && { keep: request.vault }) })
  if (reply.locked) lockVault()
  if (reply.refused) throw new ApiError(422, "vault_secret_refused", reply.error!) // shown without a reference, like the server's
  if (reply.error || reply.data === undefined) throw new Error(reply.error ?? "That didn’t work. Try again.")
  if (opens) {
    open = true
    noteUse(true)
    write(keptKey, kept ?? null)
    notify()
  }
  return reply.data as T
}
