// The web half of tools/hooks/pre-push: Prettier and ESLint on the pushed files of one workspace, as committed.
// Run in the workspace; stdin is [{path, source}], stdout {"unformatted": [path], "lint": [line]}.
// The tools, their configuration and their ignore files are the workspace's own, so it says what CI says.
import { existsSync, readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { resolve } from "node:path"
import { pathToFileURL } from "node:url"

const require = createRequire(resolve("package.json"))
const load = (name) => import(pathToFileURL(require.resolve(name)))
const files = JSON.parse(readFileSync(0, "utf8"))
const found = { unformatted: [], lint: [] }

const { default: prettier } = await load("prettier")
for (const { path, source } of files) {
  const filepath = resolve(path)
  const info = await prettier.getFileInfo(filepath, { ignorePath: [".gitignore", ".prettierignore"] })
  if (info.ignored || !info.inferredParser) continue
  const options = await prettier.resolveConfig(filepath)
  if (!(await prettier.check(source, { ...options, filepath }))) found.unformatted.push(path)
}

const scripts = files.filter((file) => /\.(tsx?|jsx?|mjs|cjs|mts|cts)$/.test(file.path))
if (scripts.length && existsSync("eslint.config.mjs")) {
  const { ESLint } = await load("eslint")
  const eslint = new ESLint()
  for (const { path, source } of scripts) {
    if (await eslint.isPathIgnored(resolve(path))) continue
    const [result] = await eslint.lintText(source, { filePath: resolve(path) })
    for (const message of result?.messages ?? []) {
      // Warnings pass, as they do in CI.
      if (message.severity === 2) found.lint.push(`${path}:${message.line}:${message.column} ${message.message}`)
    }
  }
}

console.log(JSON.stringify(found))
