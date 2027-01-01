import { expect, test } from "bun:test"
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { notices } from "../tools/notices.mjs"

test("every shipped package's licence is in the notices, our own packages only lend their dependencies", () => {
  const root = mkdtempSync(join(tmpdir(), "notices-"))
  const write = (file: string, text: string) => {
    mkdirSync(dirname(join(root, file)), { recursive: true })
    writeFileSync(join(root, file), text)
  }
  const pkg = (dir: string, json: object) => write(join(dir, "package.json"), JSON.stringify(json))
  pkg("app", { name: "app", dependencies: { "@paperboat/ui": "*", a: "1" } })
  pkg("node_modules/@paperboat/ui", { name: "@paperboat/ui", dependencies: { b: "1" } })
  write("node_modules/@paperboat/ui/LICENSE", "ours")
  pkg("node_modules/a", { name: "a", version: "1", license: "MIT" })
  write("node_modules/a/LICENSE", "text of a")
  pkg("node_modules/b", {
    name: "b",
    version: "2",
    license: "MIT OR Apache-2.0",
    author: { name: "Bea" },
    optionalDependencies: { sharp: "1" },
  })
  pkg("node_modules/sharp", { name: "sharp", version: "1", license: "Apache-2.0" })
  const text = notices(join(root, "app"))
  expect(text).toContain("text of a")
  expect(text).toContain("=== b 2 ===\n\nCopyright (c) Bea\n\nMIT License\n\nPermission is hereby granted")
  expect(text).not.toContain("ours")
  expect(text).not.toContain("=== sharp")
  pkg("node_modules/a", { name: "a", version: "1", license: "GPL-3.0" })
  rmSync(join(root, "node_modules/a/LICENSE"))
  expect(() => notices(join(root, "app"))).toThrow("declares GPL-3.0")
  rmSync(root, { recursive: true })
})
