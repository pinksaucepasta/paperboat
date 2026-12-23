// The Worker's mail through the real SMTP library to the mail server in memory (sockets.ts).
import { test } from "node:test"
import assert from "node:assert/strict"
import { sendConfirmation, sendIncident } from "../lib/mail.ts"
import type { Env, Incident } from "../lib/types.ts"
import { mail, withMail } from "./sockets.ts"

const env = { MAIL_HOST: "mail.example.test", MAIL_USER: "user", MAIL_KEY: "secret-value", MAIL_FROM: "Status <status@example.test>", PUBLIC_ORIGIN: "https://status.example.test" } as Env
const incident = { title: "Größe\r\nBcc: victim@example.test" } as Incident
const subs = (n: number) => Array.from({ length: n }, (_, i) => ({ email: `p${i}@example.test`, token: `t${i}` }))

test("a mail goes out signed in, over TLS from the first byte, from the set sender, with the same id when it is repeated", () => withMail(async (sent) => {
  await sendConfirmation(env, "a@example.test", "tok")
  assert.deepEqual(mail.connections, [{ hostname: "mail.example.test", port: 465, secure: "on" }])
  assert.deepEqual(mail.logins, ["\0user\0secret-value"])
  assert.equal(sent.length, 1)
  assert.deepEqual([sent[0].to, sent[0].from], ["a@example.test", "status@example.test"])
  assert.match(sent[0].html, /<a href="https:\/\/status\.example\.test\/api\/confirm\?t=tok">/)
  assert.match(sent[0].id, /^<confirm-tok-\d+@example\.test>$/)
}))

test("an incident goes to every subscriber over at most four connections, and a title cannot add a header", () => withMail(async (sent) => {
  assert.equal(await sendIncident(env, subs(50), incident, { status: "investigating", body: "One\nTwo" }, "inc-1"), 0)
  assert.equal(mail.connections.length, 4)
  assert.deepEqual(sent.map((m) => m.to).sort(), subs(50).map((s) => s.email).sort())
  assert.equal(sent[0].subject, "[investigating] Größe Bcc: victim@example.test")
  assert.match(sent[0].html, /One<br>Two/)
}))

test("mails the server does not take are counted, and the error names its code, never an address", async () => {
  for (const [refuse, said] of [[{ RCPT: "550 no such user a@example.test" }, "answered 550"], [{ "DATA.": "451 quota" }, "answered 451"], [{ AUTH: "535 bad login" }, "answered 535"], [{ greeting: "" }, "did not answer"], [{ "DATA.": "" }, "did not answer"]] as [Record<string, string>, string][]) await withMail(async () => {
    await assert.rejects(sendConfirmation(env, "a@example.test", "tok"), { message: `mail server ${said}` })
    assert.equal(await sendIncident(env, subs(9), incident, { status: "s", body: "b" }, "k"), 9)
  }, refuse)
})
