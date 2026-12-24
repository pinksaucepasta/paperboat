import { expect, test } from "bun:test"
import { helpLinks } from "./help-links"

test("help links: each comes from its own setting and is hidden while the setting is empty", () => {
  expect(helpLinks("https://docs.example.test", "help@example.test")).toEqual({
    docsHref: "https://docs.example.test",
    supportHref: "mailto:help@example.test",
  })
  expect(helpLinks("https://docs.example.test")).toEqual({
    docsHref: "https://docs.example.test",
    supportHref: undefined,
  })
  expect(helpLinks(undefined, "help@example.test")).toEqual({
    docsHref: undefined,
    supportHref: "mailto:help@example.test",
  })
  expect(helpLinks("", "")).toEqual({ docsHref: undefined, supportHref: undefined })
})
