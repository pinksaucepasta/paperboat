import { GhosttyCore, type GhosttyOptions } from "@wterm/ghostty"

// GhosttyCore.load() fetches and instantiates in one async step and its constructor is private. A synchronous
// restore needs both, so this rebuilds what load() does from a module compiled once.
const construct = GhosttyCore as unknown as new (
  wasm: { exports: WebAssembly.Exports; instance: WebAssembly.Instance },
  options: GhosttyOptions,
) => GhosttyCore

/** The compiled module by address: another terminal on the page starts from it without a download or a compile. */
const compiled = new Map<string, Promise<WebAssembly.Module>>()

async function compile(wasmPath: string): Promise<WebAssembly.Module> {
  const response = await fetch(wasmPath)
  if (!response.ok) throw new Error(`fetching ${wasmPath} returned ${response.status}`)
  return WebAssembly.compile(await response.arrayBuffer())
}

// Ghostty's wasm memory is never cleared: a terminal reset or re-created inside one instance keeps the cells of
// the screen before it, and they come back in rows a later reflow rebuilds. Every screen restore therefore
// starts on a fresh instance, which needs this factory to be synchronous.
export async function loadGhosttyCores(wasmPath: string): Promise<(options: GhosttyOptions) => GhosttyCore> {
  let loading = compiled.get(wasmPath)
  if (!loading) {
    loading = compile(wasmPath)
    compiled.set(wasmPath, loading)
    // A failed download is tried again by the next terminal.
    loading.catch(() => compiled.delete(wasmPath))
  }
  const loaded = await loading
  return (options) => {
    const instance = new WebAssembly.Instance(loaded, { env: { log() {} } })
    return new construct({ exports: instance.exports, instance }, { ...options, wasmPath })
  }
}
