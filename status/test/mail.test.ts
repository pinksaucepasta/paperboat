// The Worker's mail through the real SMTP library to the mail server in memory (sockets.ts). The queue for incidents is in worker.test.ts.
import { test } from "node:test"
import assert from "node:assert/strict"
import { sendConfirmation, sendProblems } from "../lib/mail.ts"
import type { Problem } from "../lib/problems.ts"
import type { Env } from "../lib/types.ts"
import { mail, withMail } from "./sockets.ts"

const env = {
  MAIL_HOST: "mail.example.test",
  MAIL_USER: "user",
  MAIL_KEY: "secret-value",
  MAIL_FROM: "Status <status@example.test>",
  PUBLIC_ORIGIN: "https://status.example.test",
  ALERT_MAIL_TO: "owner@example.test",
  MAIL_IDEMPOTENCY_HEADER: "Test-Idempotency-Key",
} as Env
const problem = (over: Partial<Problem>) =>
  ({ seq: 7, title: "Disk full", detail: "On a.", link: "", since: Date.UTC(2026, 11, 23, 9, 5), ...over }) as Problem

test("a mail goes out signed in, over TLS from the first byte, from the set sender", () =>
  withMail(async (sent) => {
    await sendConfirmation(env, "a@example.test", "tok")
    assert.deepEqual(mail.connections, [{ hostname: "mail.example.test", port: 465, secure: "on" }])
    assert.deepEqual(mail.logins, ["\0user\0secret-value"])
    assert.equal(sent.length, 1)
    assert.deepEqual([sent[0].to, sent[0].from], ["a@example.test", "status@example.test"])
    assert.match(sent[0].html, /<a href="https:\/\/status\.example\.test\/api\/confirm\?t=tok">/)
    assert.match(sent[0].id, /^<confirm-tok-\d+@example\.test>$/)
  }))

test("a repeated mail is the same mail, and other content has another key", () =>
  withMail(async (sent) => {
    for (const detail of ["On a.", "On a.", "On a and b."]) await sendProblems(env, [problem({ detail })], "now")
    assert.deepEqual(sent[0], sent[1])
    assert.match(sent[0].html, /On a\. Since 23 Dec 2026 09:05 UTC\./)
    assert.match(sent[0].key, /^[0-9a-f]{64}$/)
    assert.notEqual(sent[2].key, sent[0].key)
    assert.equal(sent[2].id, sent[0].id)
  }))

test("a title cannot add a header, and a long one fits the longest line a mail may have", () =>
  withMail(async (sent) => {
    await sendProblems(env, [problem({ title: "Größe\r\nBcc: victim@example.test" })], "now")
    assert.equal(sent[0].subject, "Paperboat: Größe Bcc: victim@example.test")
    await sendProblems(env, [problem({ title: "漢".repeat(140) })], "now")
    assert.match(sent[1].subject, /^Paperboat: 漢{90,}$/)
    assert.ok(mail.longest <= 998, String(mail.longest))
  }))

test("an error names the server's code, never an address", async () => {
  for (const [refuse, said] of [
    [{ RCPT: "550 no such user a@example.test" }, "answered 550"],
    [{ "DATA.": "451 quota" }, "answered 451"],
    [{ AUTH: "535 bad login" }, "answered 535"],
    [{ greeting: "" }, "did not answer"],
    [{ "DATA.": "" }, "did not answer"],
  ] as [Record<string, string>, string][])
    await withMail(
      () => assert.rejects(sendConfirmation(env, "a@example.test", "tok"), { message: `mail server ${said}` }),
      refuse,
    )
})
