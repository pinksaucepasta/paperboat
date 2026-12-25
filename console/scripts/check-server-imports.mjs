// Fails when a server module (app/** and lib/server/** without "use client") imports a non-component value from a
// "use client" module. Next hands the server a client reference instead: calling a function there throws
// ("Attempted to call X() from the server"), and a constant arrives as an object. Components are PascalCase; type
// imports are erased and skipped. Direct imports only; a server module reaching a client function through a plain
// helper is not seen.
// usage: node scripts/check-server-imports.mjs [console root]
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs"
import { dirname, join, relative, resolve } from "node:path"
import { fileURLToPath } from "node:url"

const root = resolve(process.argv[2] ?? join(dirname(fileURLToPath(import.meta.url)), ".."))
const shared = join(root, "../packages/ui")
const exts = [".ts", ".tsx", ".js", ".jsx", ".mjs"]
const useClient = /^(?:\s|\/\/[^\n]*\n|\/\*[\s\S]*?\*\/)*["']use client["']/
const importPattern = /import\s+((?:type\s+)?)([\s\S]*?)\s+from\s+["']([^"']+)["']/g

const sourceFiles = (dir) =>
  readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return name === "node_modules" ? [] : sourceFiles(path)
    return exts.some((ext) => name.endsWith(ext)) ? [path] : []
  })

const isFile = (path) => existsSync(path) && statSync(path).isFile()

function resolveModule(from, spec) {
  // `@/` is this app, then the shared package, as in tsconfig.json.
  const bases = spec.startsWith("@/")
    ? [root, shared].map((dir) => join(dir, spec.slice(2)))
    : spec.startsWith(".")
      ? [resolve(dirname(from), spec)]
      : []
  const candidates = bases.flatMap((base) => [
    base,
    ...exts.map((ext) => base + ext),
    ...exts.map((ext) => join(base, "index" + ext)),
  ])
  return candidates.find(isFile) ?? null
}

// Named value imports only: `type` specifiers and default or namespace imports are not checked.
function valueNames(clause) {
  const named = clause.match(/\{([\s\S]*)\}/)
  if (!named) return []
  return named[1]
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part && !/^type\s/.test(part))
    .map((part) => part.split(/\s+as\s+/)[0].trim())
}

const serverFiles = [join(root, "app"), join(root, "lib", "server")]
  .filter((dir) => existsSync(dir))
  .flatMap(sourceFiles)
  .filter((file) => !useClient.test(readFileSync(file, "utf8")))

const violations = []
for (const file of serverFiles) {
  const text = readFileSync(file, "utf8")
  for (const match of text.matchAll(importPattern)) {
    if (match[1]) continue
    const target = resolveModule(file, match[3])
    if (!target || !useClient.test(readFileSync(target, "utf8"))) continue
    for (const name of valueNames(match[2])) {
      if (/^[A-Z]/.test(name)) continue
      const line = text.slice(0, match.index).split("\n").length
      violations.push(
        `${relative(root, file)}:${line}: imports ${name} from "use client" module ${relative(root, target)}; ` +
          'move it to a module without "use client" that both sides import',
      )
    }
  }
}

if (violations.length) {
  console.error(violations.join("\n"))
  process.exit(1)
}
console.log(`server imports ok: ${serverFiles.length} server modules checked`)
