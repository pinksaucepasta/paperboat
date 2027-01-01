import { expect, test } from "bun:test"
import { bodyText, bodyView, compactJson, layoutJson } from "./body"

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

test("JSON keeps its values as written and never outgrows the page", () => {
  const source = '{"a":[],"b":{},"c":[1,"x, {y}: \\"z\\"",null],"d":1.50}'
  expect(layoutJson(source)!.text).toBe(
    '{\n  "a": [],\n  "b": {},\n  "c": [\n    1,\n    "x, {y}: \\"z\\"",\n    null\n  ],\n  "d": 1.50\n}',
  )
  expect(compactJson(layoutJson(source)!.text)).toBe(source)
  const view = (text: string) => bodyView(text, "", "application/json", true)
  expect(view(source).tree).toEqual(JSON.parse(source))
  // A tree would show another number, or one of two values: these stay text.
  expect(view('{"id":12345678901234567890}').tree).toBeUndefined()
  expect(view('{"a":1,"a":2}').tree).toBeUndefined()
  expect(view(`[${"1,".repeat(30_000)}1]`).tree).toBeUndefined()
  expect(view("[".repeat(30_000) + "]".repeat(30_000))).toEqual({})
  expect(bodyView("<a>".repeat(20_000), "", "text/xml", true).text!.length).toBeLessThan(4_000_000)
})
