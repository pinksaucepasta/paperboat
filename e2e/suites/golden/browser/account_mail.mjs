// The mail with this subject in an account's disposable inbox. args {identity, subject}: {text, urls}. The address is
// never in the result: the inbox only holds mail sent to it.
import { readIdentity, waitMessage } from "./authkit.mjs"
import { drive, fail } from "./lib.mjs"

await drive(async (h) => {
  const { mailToken } = readIdentity(h.args.identity)
  const mail = await waitMessage(mailToken, new Set(), (message) => message.subject === h.args.subject, 120000)
  if (!mail) fail(`no mail "${h.args.subject}" reached the inbox within 120 s`)
  const text = mail.text ?? ""
  return { text, urls: [...new Set(`${[].concat(mail.html ?? "").join("\n")}\n${text}`.match(/https?:\/\/[^\s<>"]+/g) ?? [])] }
})
