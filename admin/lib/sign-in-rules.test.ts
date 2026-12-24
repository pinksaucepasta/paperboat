import { expect, test } from "bun:test"
import { entries } from "./sign-in-rules"

test("a list field's entries, one per line or comma, without blanks or repeats", () => {
  expect(entries(" *@company.com\n\nlisa@example.com, 203.0.113.0/24\n*@company.com ")).toEqual([
    "*@company.com",
    "lisa@example.com",
    "203.0.113.0/24",
  ])
  expect(entries("  \n")).toEqual([])
})
