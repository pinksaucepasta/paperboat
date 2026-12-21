import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { Glob } from "bun"
import loader from "../scripts/phosphor-weights-loader.cjs"

const root = join(import.meta.dir, "..")

test("the icon loader keeps the drawn weights and drops the rest", () => {
  const source = readFileSync(join(root, "node_modules/@phosphor-icons/react/dist/defs/Gear.es.js"), "utf8")
  const weights = (text: string) => [...text.matchAll(/^ {4}"(\w+)",$/gm)].map((match) => match[1])
  expect(weights(source)).toEqual(["bold", "duotone", "fill", "light", "regular", "thin"])
  expect(weights(loader(source))).toEqual(["bold", "fill", "regular"])
  new Bun.Transpiler({ loader: "js" }).transformSync(loader(source)) // still a module
})

test("no component draws a weight the loader drops", () => {
  const drawn: string[] = []
  for (const file of new Glob("{app,components,lib}/**/*.tsx").scanSync(root)) {
    const source = readFileSync(join(root, file), "utf8")
    if (/weight(=\{?[^}>]*|: *)["'](thin|light|duotone)["']/.test(source)) drawn.push(file)
  }
  expect(drawn).toEqual([])
})
