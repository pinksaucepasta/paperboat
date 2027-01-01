// Writes public/third-party-notices.txt for the web app in the current directory: the licence texts of every package it ships to a
// browser or runs, of the Go code in its WebAssembly (public/third-party-notices-go.txt, when the WASM builds wrote it) and of the
// files given as arguments. The notice duty of MIT, BSD, Apache and OFL code.
import { existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"

const named = /^(licen[cs]e|copying|copyright|notice)([._-].*)?$/i
const read = (file) => JSON.parse(readFileSync(file, "utf8"))

function find(name, from) {
  for (let dir = from; ; dir = dirname(dir)) {
    const found = join(dir, "node_modules", name)
    if (existsSync(join(found, "package.json"))) return realpathSync(found)
    if (dir === dirname(dir)) return null
  }
}

export function notices(app, extra = []) {
  const seen = new Set()
  const texts = []
  const visit = (dir) => {
    const pkg = read(join(dir, "package.json"))
    for (const [name, optional] of [
      ...Object.keys(pkg.dependencies ?? {}).map((name) => [name, false]),
      ...Object.keys({ ...pkg.optionalDependencies, ...pkg.peerDependencies }).map((name) => [name, true]),
    ]) {
      const found = find(name, dir)
      if (!found) {
        if (!optional) throw new Error(`notices: ${name} of ${pkg.name} is not installed`)
        continue
      }
      if (seen.has(found)) continue
      seen.add(found)
      const dependency = read(join(found, "package.json"))
      if (!dependency.name.startsWith("@paperboat/")) {
        const files = readdirSync(found).filter((file) => named.test(file))
        const body = files.map((file) => readFileSync(join(found, file), "utf8").trim()).join("\n\n")
        // A package that ships no licence file: its declared licence and author are all there is to pass on.
        const declared = `Licence: ${dependency.license ?? "not declared"}\n${JSON.stringify(dependency.author ?? "")}`
        texts.push(`=== ${dependency.name} ${dependency.version} ===\n\n${body || declared}`)
      }
      visit(found)
    }
  }
  visit(resolve(app))
  texts.sort()
  const go = join(app, "public/third-party-notices-go.txt")
  for (const file of [...extra, ...(existsSync(go) ? [go] : [])]) texts.push(readFileSync(file, "utf8").trim())
  return `Paperboat includes the following third-party software.\n\n${texts.join("\n\n")}\n`
}

if (import.meta.main) {
  mkdirSync("public", { recursive: true })
  writeFileSync("public/third-party-notices.txt", notices(".", process.argv.slice(2)))
}
