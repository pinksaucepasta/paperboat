import { expect, test } from "bun:test"
import { existsSync, realpathSync } from "node:fs"
import { join } from "node:path"
import { Glob } from "bun"
import manifest from "../package.json"

const ui = join(import.meta.dir, "..")
const apps = ["console", "admin"].map((name) => join(ui, "../..", name))

// `@/x` finds an app's own file first, so a file of the same name there would replace the shared one unnoticed.
test("no app has its own copy of a shared file", () => {
  const shared = [...new Glob("{components,hooks,lib}/**/*.{ts,tsx}").scanSync(ui)].filter(
    (file) => !file.includes(".test."),
  )
  const copies = shared.flatMap((file) => {
    const path = file.replace(/\.tsx?$/, "")
    return apps
      .flatMap((app) => [".ts", ".tsx", "/index.ts", "/index.tsx"].map((end) => join(app, path + end)))
      .filter((copy) => existsSync(copy))
  })
  expect(copies).toEqual([])
})

// Two copies of React, the router or the query client would give the shared parts other contexts than the app's.
test("the apps and the shared parts use one copy of each dependency", () => {
  const packages = Object.keys(manifest.dependencies)
  const real = (dir: string, name: string) => realpathSync(join(dir, "node_modules", name))
  const twice = apps.flatMap((app) =>
    packages
      .filter((name) => existsSync(join(app, "node_modules", name)) && real(app, name) !== real(ui, name))
      .map((name) => `${app}: ${name}`),
  )
  expect(twice).toEqual([])
})
