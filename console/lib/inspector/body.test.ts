import { expect, test } from "bun:test"
import { bodyText, bodyView } from "./body"

test("text passes through", () => expect(bodyText("a\r\nb").shown).toBe("a\r\nb"))

test("base64 shows every byte as captured", () => {
  const b = bodyText(btoa(String.fromCharCode(0x89, 0x50, 0x4e, 0x47, 0, 0xff, 0x63, 0x61, 0x66, 0xe9)), "base64")
  expect(b.shown).toBe("00000000  89 50 4e 47 00 ff 63 61 66 e9                    .PNG..caf.")
  expect(b.note).toContain("10 bytes")
})

test("long base64 is cut and says so", () => {
  const b = bodyText(btoa("x".repeat(5000)), "base64")
  expect(b.shown.split("\n").length).toBe(256)
  expect(b.note).toContain("5000 bytes, first 4096 shown")
})

test("bodies are shown by their type", () => {
  expect(bodyView('{"a":1}', "", "application/json; charset=utf-8", true).text).toBe('{\n  "a": 1\n}')
  expect(bodyView('{"a":', "", "application/json", true).problem).toContain("Not valid JSON")
  expect(bodyView('{"a":', "", "application/json", false)).toEqual({})
  expect(bodyView("a=1&b=x+y", "", "application/x-www-form-urlencoded", true).fields).toEqual([
    ["a", "1"],
    ["b", "x y"],
  ])
  expect(bodyView("iVBO", "base64", "image/png", true).image).toBe("data:image/png;base64,iVBO")
  expect(bodyView("iVBO", "base64", "image/png", false)).toEqual({})
  expect(bodyView("<a><b>1</b><c/></a>", "", "application/xml", true).text).toBe("<a>\n  <b>1</b>\n  <c/>\n</a>")
  expect(bodyView("plain", "", "text/plain", true)).toEqual({})
})
