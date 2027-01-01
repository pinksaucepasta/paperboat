import { readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { join } from "node:path"
import type { Vault } from "@/lib/envvault/vault"

// The browser's Worker stood in by the real vault WASM in this process, and a vault the CLI's code sealed
// (shared/testdata/contracts/environment-e2ee-v1/cli-vault.json), for tests of the console's own vault code.

const fixturePath = join(import.meta.dir, "../../../shared/testdata/contracts/environment-e2ee-v1/cli-vault.json")

export const fixture = JSON.parse(readFileSync(fixturePath, "utf8")) as {
  password: string
  recovery_code: string
  vault: Vault
}

const wasm = (json: string, name: "" | "Keep" | "Restore" = "") =>
  (globalThis as unknown as Record<string, (json: string) => Promise<string>>)[`paperboatEnvironmentVault${name}`](json)

/** A Worker that runs the module in this process; terminating it is the lock, as in a browser. */
export class WasmWorker {
  onmessage?: (event: { data: { id: number; reply: string; kept?: string } }) => void
  onerror?: () => void
  constructor(readonly url: string) {}
  postMessage(message: { id: number; request: string; keep?: Vault; vault?: Vault; kept?: string }) {
    void this.answer(message).then((data) => this.onmessage?.({ data: { id: message.id, ...data } }))
  }
  /** As worker.js, but the keys are kept unsealed: this process has no IndexedDB to hold a browser's own key. */
  private async answer({
    request,
    keep,
    vault,
    kept,
  }: {
    request: string
    keep?: Vault
    vault?: Vault
    kept?: string
  }) {
    if (kept) return { reply: await wasm(JSON.stringify({ vault, keys: kept }), "Restore") }
    const reply = await wasm(request)
    const opened = keep && !JSON.parse(reply).error
    return { reply, kept: opened ? (JSON.parse(await wasm("", "Keep")).data as string) : undefined }
  }
  terminate() {
    void wasm(JSON.stringify({ action: "lock" }))
  }
}

export async function loadVaultWasm() {
  const assets = join(import.meta.dir, "..", "..", "public", "environment-vault")
  createRequire(import.meta.url)(join(assets, "wasm_exec.js"))
  const go = new (
    globalThis as unknown as {
      Go: new () => { importObject: WebAssembly.Imports; run(i: WebAssembly.Instance): Promise<void> }
    }
  ).Go()
  const { instance } = await WebAssembly.instantiate(
    readFileSync(join(assets, "environment-vault.wasm")),
    go.importObject,
  )
  void go.run(instance)
  for (let i = 0; i < 500 && !(globalThis as { paperboatEnvironmentVault?: unknown }).paperboatEnvironmentVault; i++) {
    await new Promise((r) => setTimeout(r, 10))
  }
}
