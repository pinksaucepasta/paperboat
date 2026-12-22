import { expect, test } from "bun:test"
import { curlOf, type Shell } from "./curl"
import type { Capture } from "./feed"

const record = (over: Partial<Capture> = {}): Capture => ({
  id: "c1",
  method: "POST",
  url: "https://app.example.test/?a=1&b=2",
  url_truncated: false,
  request_headers: {
    "X-Hostile": [`a"b\\" & %PATH% 'x`],
    "X-Forwarded-For": ["203.0.113.9"],
    "Accept-Encoding": ["gzip"],
  },
  response_headers: null,
  headers_truncated: false,
  request_body: "one\ntwo!",
  request_body_state: "complete",
  request_bytes: 8,
  response_body_state: "complete",
  response_bytes: 0,
  response_status: 200,
  error_code: "none",
  state: "complete",
  started_at: "2026-12-22T10:00:00Z",
  finished_at: "2026-12-22T10:00:01Z",
  ...over,
})

// The same expectations as TestCaptureCurlQuotesPerShell (cli/cmd/pb/inspect_curl_test.go), which also runs them.
test("each shell gets its own quoting", () => {
  expect(curlOf(record(), "bash")).toEqual({
    command: String.raw`curl -g \
  -X 'POST' \
  'https://app.example.test/?a=1&b=2' \
  -H 'X-Hostile: a"b\" & %PATH% '\''x' \
  --data-raw $'one\ntwo\x21'`,
  })
  expect(curlOf(record(), "powershell")).toEqual({
    command: String.raw`& { $f = (New-TemporaryFile).FullName; try { [IO.File]::WriteAllText($f, @'
globoff
request = "POST"
url = "https://app.example.test/?a=1&b=2"
header = "X-Hostile: a\"b\\\" & %PATH% 'x"
data-raw = "one\ntwo!"
'@); curl.exe -K $f } finally { [IO.File]::Delete($f) } }`,
  })
  expect(curlOf(record({ request_body: "x\\" }), "cmd")).toEqual({
    command: String.raw`curl -g ^
  -X ^"POST^" ^
  ^"https://app.example.test/^?a=1^&b=2^" ^
  -H ^"X-Hostile: a\^"b\\\^" ^& ^%^PATH^%^ ^'x^" ^
  --data-raw ^"x\\^"`,
  })
})

test("a visitor's text stays text in bash", () => {
  for (const value of [
    "it's; echo pwned",
    "$(echo pwned) `echo pwned` $HOME",
    "!! !echo \\ \\",
    "'\n; echo pwned; '",
    "\u001b[201~\necho pwned\t’é",
  ]) {
    const result = curlOf(record({ request_headers: { "X-Hostile": [value] }, request_body: value }), "bash")
    const command = "command" in result ? result.command : ""
    const run = Bun.spawnSync(["bash", "-c", `curl() { printf '%s\\0' "$@"; }\n${command}`])
    expect(run.stdout.toString().split("\0")).toEqual([
      "-g",
      "-X",
      "POST",
      "https://app.example.test/?a=1&b=2",
      "-H",
      `X-Hostile: ${value}`,
      "--data-raw",
      value,
      "",
    ])
  }
})

test("what a shell can't carry is refused", () => {
  expect(curlOf(record(), "cmd")).toHaveProperty("refused")
  expect(curlOf(record({ request_body: "é" }), "cmd")).toHaveProperty("refused")
  expect(curlOf(record({ request_body: "a".repeat(9000) }), "cmd")).toHaveProperty("refused")
  expect(curlOf(record({ request_body: "\u001b" }), "powershell")).toHaveProperty("refused")
  for (const shell of ["bash", "powershell", "cmd"] satisfies Shell[]) {
    expect(curlOf(record({ request_body: "a\0" }), shell)).toHaveProperty("refused")
    expect(curlOf(record({ request_body_state: "truncated" }), shell)).toHaveProperty("refused")
    expect(curlOf(record({ request_body: "", request_body_state: "dropped" }), shell)).toHaveProperty("refused")
    expect(curlOf(record({ request_body: "AAE=", request_body_encoding: "base64" }), shell)).toHaveProperty("refused")
    expect(curlOf(record({ method: "GET", request_body: "", request_bytes: 0 }), shell)).toHaveProperty("command")
  }
})
