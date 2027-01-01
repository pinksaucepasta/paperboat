// Writes public/third-party-notices.txt for the web app in the current directory: the licence texts of every package it ships to a
// browser or runs, of the Go code in its WebAssembly (public/third-party-notices-go.txt, when the WASM builds wrote it) and of the
// files given as arguments. The notice duty of MIT, BSD, Apache and OFL code.
import { existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"

const named = /^(licen[cs]e|copying|copyright|notice)([._-].*)?$/i
const read = (file) => JSON.parse(readFileSync(file, "utf8"))
// Next's image library (with libvips, LGPL): the images are built without it and the sites only use it while building.
const notShipped = new Set(["sharp"])

// For a package that ships no licence file: the text of the licence it declares (the first of "A OR B" that spdx/ has),
// under its author. Another licence stops the build, so that its duty is read before it ships.
function standard({ name, license, author }) {
  const id = String(license)
    .split(/\s+OR\s+|[()]/)
    .find((id) => existsSync(join(import.meta.dirname, "spdx", `${id}.txt`)))
  if (!id) throw new Error(`notices: ${name} ships no licence text and declares ${license}: add its text`)
  const who = (typeof author === "string" ? author : author?.name) || `the authors of ${name}`
  return `Copyright (c) ${who}\n\n${readFileSync(join(import.meta.dirname, "spdx", `${id}.txt`), "utf8").trim()}`
}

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
      if (notShipped.has(name)) continue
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
        texts.push(`=== ${dependency.name} ${dependency.version} ===\n\n${body || standard(dependency)}`)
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
