import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { mails, planName } from "@/lib/customers"

const source = (file: string) =>
  readFileSync(new URL(`../../server/internal/operatoractions/${file}`, import.meta.url), "utf8").replaceAll("%s", "\0")

test("the previewed mails say what the server sends", () => {
  const banned = source("ban_notice.go")
  const blocked = source("publication_block.go")
  for (const [mail, text] of [
    [mails.banned("\0", "\0", false), banned],
    [mails.banned("\0", "\0", true), banned],
    [mails.blocked("\0", "\0", false), blocked],
    [mails.blocked("\0", "\0", true), blocked],
  ] as const) {
    const [lead, ...rest] = mail.paragraphs[0].split(". ")
    expect(text).toContain(`${lead}.`)
    expect(text).toContain(` ${rest.join(". ")}`)
    expect(text).toContain(mail.paragraphs[1].split("\0")[0])
    expect(text).toContain(mail.subject.replaceAll("\0", "").replace("Paperboat: ", "").trim())
  }
  expect(mails.banned("your account", "spam", true).paragraphs[0]).toStartWith(
    "Paperboat banned your account. Sign-in sessions",
  )
  expect(mails.blocked("app.example.test", "spam", true).paragraphs[0]).toStartWith(
    "This address was disabled. Visitors now see",
  )
})

test("a plan reads as its name", () => {
  expect(["", "pro-month", "team-year"].map(planName)).toEqual(["Free", "Pro", "Team, yearly"])
})
