import { preload } from "react-dom"

type Manifests = Record<string, { clientModules: Record<string, { chunks: unknown[] }> }>

/**
 * The chunk setting (next.config.ts) leaves some of this page's files out of its HTML, so the browser would ask for them only
 * once the first ones had run. Named here, all are fetched together. It reads Next's own manifest: check-request-chains
 * fails (6 in a row) should that move.
 */
export function TerminalPreload() {
  const manifest = (globalThis as { __RSC_MANIFEST?: Manifests }).__RSC_MANIFEST?.["/(terminal)/terminals/[id]/page"]
  const files = Object.values(manifest?.clientModules ?? {}).flatMap((one) => one.chunks)
  // A merged file is listed with its parts, as [file, parts, sizes]; on a first visit the browser takes the file itself.
  for (const file of new Set(files.map((entry) => (Array.isArray(entry) ? entry[0] : entry))))
    if (typeof file === "string" && file.endsWith(".js")) preload(file, { as: "script" })
  return null
}
