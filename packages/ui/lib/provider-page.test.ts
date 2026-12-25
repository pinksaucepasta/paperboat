import { expect, test } from "bun:test"
import { providerPage } from "@/lib/provider-page"

test("a sign-in leaves only for a web address", () => {
  expect(providerPage("https://id.example.test/authorize?x=1")).toBe("https://id.example.test/authorize?x=1")
  expect(() => providerPage("javascript:alert(1)")).toThrow("not a web address")
})
