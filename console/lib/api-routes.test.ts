import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import spec from "../../server/docs/openapi.json"

// The console and the admin panel name their routes as strings, which the generated types do not check. The OpenAPI
// document is pinned to the server's router (openapi_contract_test.go), so every path written out in a page must be in it.
const root = join(import.meta.dir, "..", "..")
const routes = Object.keys(spec.paths).map((path) => path.split("/"))
const served = (path: string) =>
  routes.some(
    (route) =>
      route.length === path.split("/").length &&
      path.split("/").every((part, i) => part === route[i] || route[i].startsWith("{") || part === "{}"),
  )

// A path literal: one that starts with /v1/ anywhere, or the first argument of api()/post(), which the console writes
// without the prefix.
const written = /["'`](\/v1\/[^"'`\s]*)["'`]|\b(?:api|post)(?:<[^()"'`]*(?:"[^"]*")?[^()"'`]*>)?\(\s*["'`]([a-z][^"'`\s]*)["'`]/g

const normalize = (raw: string) =>
  raw
    .replace(/\$\{(?:[^{}]|\{[^{}]*\})*\}/g, "{}")
    .split("?")[0]
    .replace(/([^/]){}$/, "$1") // a suffix made in code, such as a query

test("every path the console and the admin panel write out is a route of the server", () => {
  const unknown: string[] = []
  let seen = 0
  for (const app of ["console", "admin"]) {
    for (const file of new Bun.Glob("{app,components,lib}/**/*.{ts,tsx}").scanSync(join(root, app))) {
      if (/\.(test|d)\.tsx?$/.test(file)) continue
      for (const [, full, relative] of readFileSync(join(root, app, file), "utf8").matchAll(written)) {
        const path = normalize(full ?? `/v1/${relative}`)
        seen++
        if (!served(path)) unknown.push(`${app}/${file}: ${path}`)
      }
    }
  }
  expect(seen).toBeGreaterThan(200)
  expect(unknown).toEqual([])
})
