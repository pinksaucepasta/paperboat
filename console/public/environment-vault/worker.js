// Runs the ENV vault WASM (cli/cmd/environmentvault-wasm) off the page's thread. The keys live only in this worker's
// WASM memory, and sealed with a key of this browser that no script can read out, so the vault is still open after a
// page load: the page holds the sealed keys (lib/envvault/crypto.ts) and dropping them, with this worker, is the lock.
// Built assets (gitignored):
// environment-vault.wasm and wasm_exec.js, from scripts/build-environment-vault-wasm.sh.
// Both carry the version this worker was asked for with: browsers keep them for good (next.config.ts).
const version = self.location.search
const module = fetch(`/environment-vault/environment-vault.wasm${version}`)
module.catch(() => {}) // reported below
importScripts(`/environment-vault/wasm_exec.js${version}`)

const ready = (async () => {
  const go = new Go()
  const response = await module
  if (!response.ok) throw new Error("ENV cryptography is unavailable.")
  const { instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject)
  void go.run(instance)
  for (let i = 0; i < 500 && !self.paperboatEnvironmentVault; i++) await new Promise((r) => setTimeout(r, 10))
  if (!self.paperboatEnvironmentVault) throw new Error("ENV cryptography did not start.")
})()

/** This browser's own key, made once. Not extractable: it seals and opens here, and nothing can copy it. */
async function browserKey() {
  const db = await new Promise((resolve, reject) => {
    const open = indexedDB.open("paperboat-vault", 1)
    open.onupgradeneeded = () => open.result.createObjectStore("keys")
    open.onsuccess = () => resolve(open.result)
    open.onerror = () => reject(open.error)
  })
  const store = (mode, use) =>
    new Promise((resolve, reject) => {
      const request = use(db.transaction("keys", mode).objectStore("keys"))
      request.onsuccess = () => resolve(request.result)
      request.onerror = () => reject(request.error)
    })
  try {
    const known = () => store("readonly", (keys) => keys.get("key"))
    const key = await known()
    if (key) return key
    const made = await crypto.subtle.generateKey({ name: "AES-GCM", length: 256 }, false, ["encrypt", "decrypt"])
    // Two tabs can make one at once: the first is kept, and both use that one.
    await store("readwrite", (keys) => keys.add(made, "key")).catch(() => {})
    return await known()
  } finally {
    db.close()
  }
}

const bytes = (text) => Uint8Array.from(atob(text), (c) => c.charCodeAt(0))
const text = (raw) => btoa(String.fromCharCode(...raw))
const sealing = (iv, vault) => ({ name: "AES-GCM", iv, additionalData: new TextEncoder().encode(vault.document_id) })

/** The open vault's keys, sealed for this browser and this version of the vault. */
async function keep(vault) {
  const { data } = JSON.parse(await self.paperboatEnvironmentVaultKeep(""))
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const sealed = await crypto.subtle.encrypt(sealing(iv, vault), await browserKey(), bytes(data))
  return text(iv) + "." + text(new Uint8Array(sealed))
}

async function restore(vault, kept) {
  const [iv, sealed] = kept.split(".").map(bytes)
  const keys = await crypto.subtle.decrypt(sealing(iv, vault), await browserKey(), sealed)
  return self.paperboatEnvironmentVaultRestore(JSON.stringify({ vault, keys: text(new Uint8Array(keys)) }))
}

self.onmessage = async ({ data }) => {
  try {
    await ready
    const reply = data.kept
      ? await restore(data.vault, data.kept)
      : ((await self.paperboatEnvironmentVault(data.request)) ?? JSON.stringify({ error: "Invalid ENV operation." }))
    // A browser that stores nothing keeps the vault open until the page goes.
    const kept = data.keep && !JSON.parse(reply).error ? await keep(data.keep).catch(() => undefined) : undefined
    postMessage({ id: data.id, reply, kept })
  } catch (error) {
    postMessage({
      id: data.id,
      reply: JSON.stringify({ error: error instanceof Error ? error.message : "ENV cryptography failed." }),
    })
  }
}
