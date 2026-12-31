"use client"

import { api, ApiError, type Data, type Me, type Schemas } from "@/lib/api"
import { lockVault, vaultCrypto } from "@/lib/envvault/crypto"

const loadFailed =
  "Couldn’t load your environment variables safely, so nothing is shown. Reload the page. If it keeps happening, contact support."

/*
 * ENV in the browser, the same calls the CLI makes (`pb env set/list`) with the console's session: the encrypted
 * vault, one scope per place, one record per variable, and a host layer for every machine that has no key for the
 * scope yet. Names are listed, values are written and copied; no function here can return a value.
 */

export type Vault = Schemas["EnvironmentPasswordVault"]
/**
 * What a variable is set for: `kind` "team" is the workspace's shared set, "personal" is all the user's machines, or
 * one of them with `machine`.
 */
export type EnvScope = { kind: "personal" | "team"; owner: string; machine: string; workspace: string }
type Scope = Schemas["EnvironmentVaultScope"]
export type EnvRecord = Schemas["VaultRecordState"]
type RecordsPage = Data<"/v1/environment/scopes/{owner_kind}/{owner_id}/records">
type WorkspaceRecords = Data<"/v1/environment/records">
type Recipient = Schemas["EnvironmentVaultLayerRecipient"]
type RecipientsPage = Data<"/v1/environment/layers">
type Team = Data<"/v1/environment/teams/{team_id}">

/** Some machines still need their key for this scope; the saved change reaches them after a retry. */
export class DeliveryPending extends Error {
  constructor(readonly failed: number) {
    super(
      `Saved. ${failed === 1 ? "One machine" : `${failed} machines`} will receive it after your next change, or run pb env resume.`,
    )
  }
}

const json = { "content-type": "application/json" }
export const operationId = () => {
  const b = crypto.getRandomValues(new Uint8Array(16))
  b[6] = (b[6] & 0x0f) | 0x40
  b[8] = (b[8] & 0x3f) | 0x80
  const h = Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("")
  return `operation_${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`
}
const query = (scope: EnvScope, extra: Record<string, string> = {}) =>
  new URLSearchParams({ workspace: scope.workspace, machine_id: scope.machine, ...extra })
const scopePath = (scope: EnvScope) => `environment/scopes/${scope.kind}/${encodeURIComponent(scope.owner)}`
const notFound = (error: unknown) => error instanceof ApiError && error.status === 404

const vaultState = (signal?: AbortSignal) =>
  api<Data<"/v1/environment-vault">>("environment-vault?workspace=personal", { signal })

/** The account's encrypted vault, or null before `pb env init` has created one. */
export async function readVault(signal?: AbortSignal): Promise<Vault | null> {
  return (await vaultState(signal)).vault
}

/** The vault's issuer, which a new vault must carry: the server names it when none exists yet. */
export async function vaultIssuer(): Promise<string> {
  const { issuer, vault } = await vaultState()
  if (vault) throw new Error("Your variables are already set up.")
  return issuer
}

/**
 * The password (or the recovery code, or what a passkey returned) never leaves the browser: it opens the vault inside the worker.
 * A recovery code opens it too, but the vault stays closed to the page until a new password is
 * published (see `recoverVault`).
 */
export async function unlockVault(
  secret: string | { passkey: Schemas["EnvironmentVaultPasskey"]; prf: string },
  kind: "password" | "recovery" = "password",
): Promise<void> {
  const [vault, me] = await Promise.all([readVault(), api<Me>("me")])
  if (!vault) throw new ApiError(404, "not_found", "Your variables aren’t set up yet.")
  if (vault.account_id !== me.id) {
    lockVault()
    throw new Error("These variables belong to another account. Sign in again.")
  }
  await vaultCrypto(
    typeof secret !== "string"
      ? { action: "passkey-unlock", vault, ...secret }
      : kind === "recovery"
        ? { action: "recover", vault, code: secret.replace(/\s+/g, "") }
        : { action: "unlock", vault, password: secret },
  )
}

export async function currentVault(signal?: AbortSignal): Promise<Vault> {
  const vault = await readVault(signal)
  if (!vault) throw new Error("Your variables aren’t set up yet.")
  return vault
}

function sameScope(
  scope: EnvScope,
  item: { workspace_id: string; owner_kind: string; owner_id: string; machine_id: string },
) {
  return (
    item.workspace_id === scope.workspace &&
    item.owner_kind === scope.kind &&
    item.owner_id === scope.owner &&
    item.machine_id === scope.machine
  )
}

export async function readScope(scope: EnvScope, signal?: AbortSignal): Promise<Scope | null> {
  try {
    const anchor = await api<Scope>(`${scopePath(scope)}?${query(scope)}`, { signal })
    if (!sameScope(scope, anchor))
      throw new Error(loadFailed, { cause: "The encrypted scope did not match the one requested." })
    return anchor
  } catch (error) {
    if (notFound(error)) return null
    throw error
  }
}

/** Every record of a scope as of one sequence number (`sequence`), which a re-encryption must name. */
export async function readRecords(
  scope: EnvScope,
  signal?: AbortSignal,
): Promise<{ records: EnvRecord[]; sequence: number }> {
  const records: EnvRecord[] = []
  const seen = new Set<string>()
  let through: number | undefined
  let cursor: string | undefined
  for (;;) {
    const params = query(scope, { after_sequence: "0", limit: "200" })
    if (through !== undefined) params.set("through_sequence", String(through))
    if (cursor) params.set("cursor", cursor)
    const page = await api<RecordsPage>(`${scopePath(scope)}/records?${params}`, { signal })
    if (page.items.length > 200 || (through !== undefined && page.sequence !== through)) {
      throw new Error(loadFailed, { cause: "ENV record paging was invalid. Nothing is shown." })
    }
    through ??= page.sequence
    for (const record of page.items) {
      if (!sameScope(scope, record) || seen.has(record.record_id) || record.sequence > through) {
        throw new Error(loadFailed, { cause: "An encrypted ENV record did not match its scope." })
      }
      seen.add(record.record_id)
      records.push(record)
    }
    if (page.next_cursor === undefined) return { records, sequence: through }
    if (!page.next_cursor || page.items.length === 0 || page.next_cursor === cursor) {
      throw new Error(loadFailed, { cause: "ENV record paging did not advance." })
    }
    cursor = page.next_cursor
  }
}

export type Variable = { name: string; scope: EnvScope; record: EnvRecord }

/**
 * Every variable the user can read in a workspace, wherever it is set: one read, opened in the worker. Needs the
 * vault unlocked; values are never read out. `teamKeyMissing`: the team has variables, and this vault lacks its key.
 */
export async function listVariables(
  workspace: string,
  signal?: AbortSignal,
): Promise<{ variables: Variable[]; teamKeyMissing: boolean }> {
  const [vault, records] = await Promise.all([currentVault(signal), workspaceRecords(workspace, signal)])
  const names: { name: string }[] = []
  // At least one call, which is what refuses a locked vault.
  do {
    const part = records.slice(names.length, names.length + 1000)
    const opened = await vaultCrypto<{ names: { name: string }[] }>({ action: "record-names", vault, records: part })
    names.push(...opened.names)
  } while (names.length < records.length)
  const variables = records.map((record, index) => ({
    name: names[index].name,
    record,
    scope: {
      kind: record.owner_kind as EnvScope["kind"],
      owner: record.owner_id,
      machine: record.machine_id,
      workspace: record.workspace_id,
    },
  }))
  return {
    variables: variables.filter((variable) => variable.name),
    teamKeyMissing: variables.some((variable) => !variable.name),
  }
}

async function workspaceRecords(workspace: string, signal?: AbortSignal): Promise<EnvRecord[]> {
  const records: EnvRecord[] = []
  let cursor: string | undefined
  for (;;) {
    const params = new URLSearchParams({ workspace, limit: "200", ...(cursor && { cursor }) })
    const page = await api<WorkspaceRecords>(`environment/records?${params}`, { signal })
    if (page.items.some((record) => record.workspace_id !== workspace)) {
      throw new Error(loadFailed, { cause: "An encrypted variable did not match its workspace." })
    }
    records.push(...page.items)
    if (!page.next_cursor) return records
    if (page.next_cursor === cursor || page.items.length === 0)
      throw new Error(loadFailed, { cause: "The variable list did not advance." })
    cursor = page.next_cursor
  }
}

const coordinates = (scope: EnvScope) => ({
  kind: scope.kind,
  owner: scope.owner,
  machine: scope.machine,
  workspace_id: scope.workspace,
})

async function ensureAnchor(scope: EnvScope, vault: Vault): Promise<Scope> {
  const existing = await readScope(scope)
  if (existing) return existing
  const { envelope } = await vaultCrypto<{ envelope: string }>({ action: "scope-create", vault, ...coordinates(scope) })
  try {
    const created = await api<Scope>(`${scopePath(scope)}?${query(scope)}`, {
      method: "PUT",
      headers: json,
      body: JSON.stringify({ operation_id: operationId(), envelope }),
    })
    if (!sameScope(scope, created))
      throw new Error(loadFailed, { cause: "The encrypted scope did not match the one requested." })
    return created
  } catch (error) {
    // A lost response may still have committed the anchor.
    const committed = await readScope(scope).catch(() => null)
    if (committed) return committed
    throw error
  }
}

async function recipients(scope: EnvScope): Promise<Recipient[]> {
  const items: Recipient[] = []
  for (let offset = 0, pages = 0; pages < 100; pages++) {
    const params = new URLSearchParams({
      workspace: scope.workspace,
      owner_kind: scope.kind,
      owner_id: scope.owner,
      machine_id: scope.machine,
      state: "pending",
      limit: "50",
      offset: String(offset),
    })
    const page = await api<RecipientsPage>(`environment/layers?${params}`)
    const p = page.pagination
    if (page.items.length > 50 || p.offset !== offset || p.total < offset + page.items.length) {
      throw new Error(loadFailed, { cause: "ENV recipient paging was invalid." })
    }
    items.push(...page.items)
    if (p.next_offset === null) {
      if (p.total !== offset + page.items.length)
        throw new Error(loadFailed, { cause: "The ENV recipient list was incomplete." })
      return items
    }
    if (page.items.length === 0 || p.next_offset !== offset + page.items.length) {
      throw new Error(loadFailed, { cause: "ENV recipient paging did not advance." })
    }
    offset = p.next_offset
  }
  throw new Error("Too many ENV recipients.")
}

/**
 * Like the CLI after every set: each machine allowed to receive this scope but holding no key
 * for it gets one, sealed in the worker to that machine's registered key. Machines that already
 * have the key read new records themselves at their next launch, so most edits seal nothing.
 */
async function deliver(scope: EnvScope, vault: Vault, anchor: Scope): Promise<void> {
  const pending = await recipients(scope)
  if (pending.length === 0) return
  const team =
    scope.kind === "team"
      ? await api<Team>(
          `environment/teams/${encodeURIComponent(scope.owner)}?workspace=${encodeURIComponent(scope.workspace)}`,
        )
      : undefined
  if (team && team.entitled === false) {
    throw new ApiError(
      403,
      "team_entitlement_required",
      "An active Team plan is needed to send Team variables to machines.",
    )
  }
  let failed = 0
  for (const recipient of pending) {
    try {
      const layer = await vaultCrypto<{ operation_id: string; envelope: string }>({
        action: "host-layer",
        vault,
        scope: anchor,
        workspace_id: scope.workspace,
        recipient_metadata: recipient,
        operation_id: operationId(),
        ...(team ? { team } : {}),
      })
      await api(
        `environment/layers/${encodeURIComponent(recipient.machine_id)}?workspace=${encodeURIComponent(scope.workspace)}`,
        {
          method: "PUT",
          headers: json,
          body: JSON.stringify({ operation_id: layer.operation_id, envelope: layer.envelope }),
        },
      )
    } catch {
      failed++
    }
  }
  if (failed) throw new DeliveryPending(failed)
}

/** A named vault some variables are copied from, as the engine opens it (`vaultSource` in recipe-vaults). */
export type VaultSource = { name: string; wraps: unknown; key_epoch: number; envelope?: string; names: string[] }

/** What to set: typed values, the text of a .env file, or variables copied from another place (opened in the worker). */
export type Source =
  { values: { name: string; value: string }[] } | { text: string } | { copy: EnvRecord[] } | { copy_vault: VaultSource }

/** The names a .env file's text would set, and the lines it skips. */
export const readDotenv = (text: string) =>
  vaultCrypto<{ names: string[]; skipped: { line: number; name?: string; reason: string }[] }>({
    action: "dotenv",
    text,
  })

async function writeRecords(scope: EnvScope, change: Source & { deleted?: boolean; windows_names?: boolean }) {
  const [vault, existing, records] = await Promise.all([
    currentVault(),
    readScope(scope),
    readRecords(scope)
      .then((read) => read.records)
      .catch((error: unknown) => {
        if (notFound(error)) return [] // nothing was ever set here
        throw error
      }),
  ])
  const anchor = existing ?? (await ensureAnchor(scope, vault))
  const sealed = await vaultCrypto<{ records: { expected_revision: number; envelope: string }[] }>({
    action: "records-write",
    vault,
    scope: anchor,
    records,
    ...coordinates(scope),
    ...change,
  })
  try {
    await api(`${scopePath(scope)}/records?${query(scope)}`, {
      method: "PUT",
      headers: json,
      body: JSON.stringify({ operation_id: operationId(), records: sealed.records }),
    })
  } catch (error) {
    // The server says what one place holds and what to do.
    if (error instanceof ApiError && error.status === 409 && error.code !== "record_capacity_exceeded") {
      throw new Error("This changed on another machine. Reload and try again.")
    }
    throw error
  }
  await deliver(scope, vault, anchor)
}

/** Sets every variable of `source`, or none. `windows`: they reach a Windows machine, where A and a are one name. */
export const saveVariables = (scope: EnvScope, source: Source, windows = false) =>
  writeRecords(scope, { ...source, windows_names: windows })

export const removeVariables = (scope: EnvScope, names: string[]) =>
  writeRecords(scope, { values: names.map((name) => ({ name, value: "" })), deleted: true })

/** The places whose key one machine still lacks: it was added, or paired again, after they were last changed. */
export async function placesMissingOn(machine: string, workspace: string, signal?: AbortSignal): Promise<EnvScope[]> {
  const params = new URLSearchParams({ workspace })
  const context = await api<Data<"/v1/environment/layers/{machine_id}">>(
    `environment/layers/${encodeURIComponent(machine)}?${params}`,
    { signal },
  )
  return context.layers
    .filter((layer) => layer.state === "pending")
    .map(({ source }) => ({
      kind: source.owner_kind,
      owner: source.owner_id,
      machine: source.machine_id,
      workspace: source.workspace_id,
    }))
}

/** Gives every machine that still lacks a place's key that key. */
export async function sendKeys(scopes: EnvScope[]): Promise<void> {
  const vault = await currentVault()
  for (const scope of scopes) {
    const anchor = await readScope(scope)
    if (anchor) await deliver(scope, vault, anchor)
  }
}
