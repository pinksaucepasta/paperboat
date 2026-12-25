import { expect, test } from "bun:test"
import { tokenId } from "@/lib/recipe-token"

// The token itself is made by the vault module: lib/wasm-boundary.test.ts.
test("a listed token gives its id", () => {
  expect(tokenId("pbr_abcdefghij_…")).toBe("abcdefghij")
  expect(tokenId("pbr_x")).toBeUndefined()
})
