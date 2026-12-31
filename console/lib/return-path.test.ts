import { expect, test } from "bun:test"
import { safeReturnPath, userCodeOf } from "@/lib/return-path"

test("a return path stays in the console", () => {
  for (const path of ["/config", "/config?tab=sync", "/"]) expect(safeReturnPath(path)).toBe(path)
  // Browsers read a backslash as a slash and drop tabs, so these leave for another host.
  for (const path of [
    "/\\evil.example.test",
    "/\t/evil.example.test",
    "//evil.example.test",
    "https://evil.example.test",
    "config",
    "",
    null,
  ])
    expect(safeReturnPath(path)).toBeUndefined()
})

test("the code of a pb or phone sign-in is read from its own page only", () => {
  expect(userCodeOf("/cli/authorize?code=ABCD-2345")).toBe("ABCD-2345")
  for (const path of [
    undefined,
    "/",
    "/cli/authorize",
    "/cli/authorize?code=",
    "/cli/authorize?code=a%0Ab",
    "/tunnels?code=ABCD-2345",
  ])
    expect(userCodeOf(path)).toBeUndefined()
})

test("the GitHub pages use it", async () => {
  const page = await Bun.file(new URL("../components/github/github-connect.tsx", import.meta.url)).text()
  expect(page).not.toContain('startsWith("/")')
  expect(page.match(/safeReturnPath\(/g)?.length).toBeGreaterThan(0)
})
