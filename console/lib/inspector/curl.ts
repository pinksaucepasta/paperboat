import type { Capture } from "@/lib/inspector/feed"
import { fixedHeader, publicUrl } from "@/lib/inspector/capture"

/** A visitor chose the address, headers and body, so each shell needs its own quoting: what is inert in one runs in another. */
export type Shell = "bash" | "powershell" | "cmd"

export const shellNames: Record<Shell, string> = { powershell: "PowerShell", cmd: "Command Prompt", bash: "bash" }

type Result = { command: string } | { refused: string }

class Refused extends Error {}

const control = /[\u0000-\u001f\u007f-\u009f]/

/**
 * Also for zsh. Control characters could end a paste early, and "!" recalls history even in some quoted text, so both
 * are written as escapes.
 */
function bashQuote(value: string) {
  if (value.includes("\0")) throw new Refused("This request has characters a command can’t carry. Use Replay.")
  if (!control.test(value) && !value.includes("!")) return `'${value.replaceAll("'", `'\\''`)}'`
  const escaped = value.replace(/[\\'!\u0000-\u001f\u007f-\u009f]/g, (character) => {
    if (character === "\\" || character === "'") return `\\${character}`
    if (character === "\n") return "\\n"
    return [...new TextEncoder().encode(character)].map((byte) => `\\x${byte.toString(16).padStart(2, "0")}`).join("")
  })
  return `$'${escaped}'`
}

const configEscapes: Record<string, string> = { "\\": "\\\\", '"': '\\"', "\n": "\\n", "\r": "\\r", "\t": "\\t" }

/** A value in curl's own config file. */
function configQuote(value: string) {
  const quoted = value.replace(/[\\"\n\r\t]/g, (character) => configEscapes[character])
  if (control.test(quoted)) throw new Refused("This request has characters a command can’t carry. Use Replay.")
  return `"${quoted}"`
}

/**
 * Quotes for curl's argument parser, then escapes that for cmd. Every quote is escaped too, so cmd never thinks it is
 * inside one; the escape after a % keeps %NAME% from naming a variable.
 */
function cmdQuote(value: string) {
  if (/[^ -~]/.test(value))
    throw new Refused("Command Prompt can’t carry its line breaks or special characters. Copy it for PowerShell.")
  const argument = `"${value.replace(/(\\*)"/g, '$1$1\\"').replace(/\\+$/, "$&$&")}"`
  return argument.replace(/%[a-z0-9 _\-./:,=\\]|[^a-z0-9 _\-./:,=\\]/gi, (found) =>
    [...found].map((each) => `^${each}`).join(""),
  )
}

/** The request as a curl command through the public address, or why there is none (cli/cmd/pb/inspect_curl.go writes the same). */
export function curlOf(record: Capture, shell: Shell): Result {
  if (record.request_body_encoding === "base64")
    return { refused: "A binary body can’t be written as a curl command. Use Replay." }
  if (record.request_body_state === "truncated" || (!record.request_body && record.request_bytes > 0))
    return { refused: "The request body wasn’t kept in full, so curl would send something else." }
  const options: [flag: string, name: string, value: string][] = []
  if (record.method !== "GET" || record.request_body) options.push(["-X ", "request", record.method])
  options.push(["", "url", publicUrl(record)])
  for (const [name, values] of Object.entries(record.request_headers ?? {}).sort(([a], [b]) => a.localeCompare(b)))
    if (!fixedHeader(name) && name.toLowerCase() !== "accept-encoding")
      for (const value of values) options.push(["-H ", "header", `${name}: ${value}`])
  if (record.request_body) options.push(["--data-raw ", "data-raw", record.request_body])
  try {
    if (shell === "powershell") {
      // The request goes to curl as a config file: Windows PowerShell drops quotes from arguments, and on a UTF-8 console
      // starts what it pipes with a byte order mark that curl refuses. Nothing in a here-string is special but a line
      // that starts with '@, and every line here starts with an option's name.
      const config = ["globoff", ...options.map(([, name, value]) => `${name} = ${configQuote(value)}`)].join("\n")
      return {
        command: `& { $f = (New-TemporaryFile).FullName; try { [IO.File]::WriteAllText($f, @'\n${config}\n'@); curl.exe -K $f } finally { [IO.File]::Delete($f) } }`,
      }
    }
    const quote = shell === "cmd" ? cmdQuote : bashQuote
    // -g: curl would otherwise turn [1-1000] in the address into a thousand requests.
    const command = ["curl -g", ...options.map(([flag, , value]) => flag + quote(value))].join(
      shell === "cmd" ? " ^\n  " : " \\\n  ",
    )
    if (shell === "cmd" && command.length > 8000)
      return { refused: "It’s too long for Command Prompt. Copy it for PowerShell." }
    return { command }
  } catch (error) {
    if (error instanceof Refused) return { refused: error.message }
    throw error
  }
}
