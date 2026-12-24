// Stands in for cloudflare:sockets, which Node has not: every connection reaches one mail server in memory, so the tests run the real SMTP
// library. Loaded before the tests (package.json); a test sets `mail.refuse` and reads `mail.sent`.
import { registerHooks } from "node:module"

registerHooks({
  resolve: (name, context, next) =>
    name === "cloudflare:sockets" ? { url: import.meta.url, shortCircuit: true } : next(name, context),
})
;(Uint8Array.prototype as { toBase64?: () => string }).toBase64 ??= function (this: Uint8Array) {
  return Buffer.from(this).toString("base64")
} // Workers has it, Node 24 not

export interface Sent {
  to: string
  from: string
  subject: string
  html: string
  id: string
  key: string
}
/** `refuse`: the answer to a verb instead of a yes ("DATA." is the finished mail); an empty one hangs up. */
export const mail = {
  sent: [] as Sent[],
  refuse: {} as Record<string, string>,
  connections: [] as { hostname: string; port: number; secure?: string }[],
  logins: [] as string[],
  longest: 0,
}
/** Runs `body` with an empty mail server that answers `refuse` instead of yes. */
export async function withMail<T>(body: (sent: Sent[]) => Promise<T>, refuse: Record<string, string> = {}): Promise<T> {
  Object.assign(mail, { sent: [], refuse, connections: [], logins: [], longest: 0 })
  try {
    return await body(mail.sent)
  } finally {
    mail.refuse = {}
  }
}

const unquote = (text: string) =>
  Buffer.from(
    text.replace(/=\r\n/g, "").replace(/=([0-9A-F]{2})/g, (_, hex) => String.fromCharCode(parseInt(hex, 16))),
    "latin1",
  ).toString()

export function connect(address: { hostname: string; port: number }, options?: { secureTransport?: string }) {
  mail.connections.push({ ...address, secure: options?.secureTransport })
  const outgoing = new TransformStream<Uint8Array>(undefined, undefined, { highWaterMark: 100 }),
    out = outgoing.writable.getWriter()
  const answer = (verb: string, yes: string) => {
    const line = mail.refuse[verb] ?? yes
    return (line ? out.write(new TextEncoder().encode(line + "\r\n")) : out.close()).catch(() => {})
  }
  let buffer = "",
    inMail = false,
    from = "",
    to = ""
  void answer("greeting", "220 ready")
  const writable = new WritableStream<Uint8Array>({
    write(chunk) {
      buffer += new TextDecoder().decode(chunk)
      for (;;) {
        const end = buffer.indexOf(inMail ? "\r\n.\r\n" : "\r\n")
        if (end < 0) return
        const text = buffer.slice(0, end)
        buffer = buffer.slice(end + (inMail ? 5 : 2))
        const verb = text.split(" ")[0]
        if (inMail) {
          inMail = false
          mail.longest = Math.max(mail.longest, ...text.split("\r\n").map((line) => line.length))
          const header = (name: string) => new RegExp(`^${name}: (.*)$`, "m").exec(text)?.[1].trim() ?? ""
          const html = /Content-Type: text\/html[^]*?\r\n\r\n([^]*?)\r\n\r\n--/.exec(text)?.[1] ?? ""
          const subject = header("Subject").replace(/=\?UTF-8\?Q\?(.*?)\?=/, (_, q: string) =>
            unquote(q.replace(/_/g, " ")),
          )
          if (!("DATA." in mail.refuse))
            mail.sent.push({
              to,
              from,
              subject,
              html: unquote(html.replace(/\r\n\.\./g, "\r\n.")),
              id: header("Message-ID"),
              key: header("Test-Idempotency-Key"),
            })
          void answer("DATA.", "250 taken")
        } else if (verb === "EHLO") void answer(verb, "250-mail.example.test\r\n250 AUTH PLAIN LOGIN")
        else if (verb === "AUTH") {
          mail.logins.push(Buffer.from(text.split(" ")[2], "base64").toString())
          void answer(verb, "235 welcome")
        } else if (verb === "DATA") {
          inMail = !("DATA" in mail.refuse)
          void answer(verb, "354 go on")
        } else {
          if (verb === "MAIL") from = /<(.*)>/.exec(text)![1]
          if (verb === "RCPT") to = /<(.*)>/.exec(text)![1]
          void answer(verb, "250 ok")
        }
      }
    },
  })
  return {
    opened: Promise.resolve({}),
    closed: Promise.resolve(),
    readable: outgoing.readable,
    writable,
    close: async () => {
      await out.close().catch(() => {})
    },
  }
}
