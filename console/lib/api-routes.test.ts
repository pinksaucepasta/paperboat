import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import spec from "../../server/docs/openapi.json"

// The console and the admin panel name their routes as strings, which the generated types do not check. The OpenAPI
// document is pinned to the server's router (openapi_contract_test.go), so every path written out in a page must be in it.
const root = join(import.meta.dir, "..", "..")
const routes = Object.keys(spec.paths).map((path) => path.split("/"))
// A segment may hold a value made in code ("{}"), and a path may be the base a page adds an action to.
const served = (path: string) => {
  const parts = path.split("/")
  return routes.some(
    (route) =>
      route.length >= parts.length &&
      parts.every(
        (part, i) => route[i].startsWith("{") || new RegExp(`^${part.replaceAll("{}", ".*")}$`).test(route[i]),
      ),
  )
}

// A path literal: one that starts with /v1/ anywhere, or the first argument of api()/post(), which the console writes
// without the prefix.
const written =
  /["'`](\/v1\/[^"'`\s]*)["'`]|\b(?:api|post)(?:<[^()"'`]*(?:"[^"]*")?[^()"'`]*>)?\(\s*["'`]([a-z][^"'`\s]*)["'`]/g

// Values put into a path become "{}" before the literal is read: they may hold spaces and quotes.
const values = /\$\{(?:[^{}]|\{[^{}]*\})*\}/g

// Not the server's: the apps' own relays to it, comments ("/v1/x/..."), and the inspector, which the computer answers.
const elsewhere = (path: string) => path.endsWith("...") || path.startsWith("/v1/inspector/")

const normalize = (raw: string) => raw.split("?")[0].replace(/([^/]){}$/, "$1") // a suffix made in code, such as a query

test("every path the console and the admin panel write out is a route of the server", () => {
  const unknown: string[] = []
  let seen = 0
  for (const app of ["console", "admin"]) {
    for (const file of new Bun.Glob("{app,components,lib}/**/*.{ts,tsx}").scanSync(join(root, app))) {
      if (/\.(test|d)\.tsx?$|^app\/api\/|api-validate\.ts$/.test(file)) continue
      for (const [, full, relative] of readFileSync(join(root, app, file), "utf8")
        .replace(values, "{}")
        .matchAll(written)) {
        const path = normalize(full ?? `/v1/${relative}`)
        seen++
        if (!elsewhere(path) && !served(path)) unknown.push(`${app}/${file}: ${path}`)
      }
    }
  }
  expect(seen).toBeGreaterThan(200)
  expect(unknown).toEqual([])
})
