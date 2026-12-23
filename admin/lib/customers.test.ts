import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { mails, planName } from "@/lib/customers"

const source = (file: string) => readFileSync(new URL(`../../server/internal/operatoractions/${file}`, import.meta.url), "utf8").replaceAll("%s", "\0")

test("the previewed mails say what the server sends", () => {
  const banned = source("ban_notice.go")
  const blocked = source("publication_block.go")
  for (const [mail, text] of [
    [mails.banned("\0", "\0"), banned],
    [mails.blocked("\0", "\0"), blocked],
  ] as const) {
    expect(text).toContain(mail.paragraphs[0])
    expect(text).toContain(mail.paragraphs[1].split("\0")[0])
    expect(text).toContain(mail.subject.replaceAll("\0", "").replace("Paperboat: ", "").trim())
  }
})

test("a plan reads as its name", () => {
  expect(["", "pro_monthly", "team_yearly"].map(planName)).toEqual(["Free", "Pro", "Team, yearly"])
})
