import { afterEach, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import {
  accessText,
  agentHost,
  agentName,
  agentWithHost,
  approvalStateText,
  argumentRows,
  argumentsText,
  decideMcpApproval,
  disconnectMcpClient,
  isLoopbackRedirect,
  mcpEndpoint,
  mcpPhrase,
  newlyGranted,
  setMcpClientToolsets,
  setups,
  toolTitle,
  toolsetsFor,
  withToolset,
  writeToolsets,
} from "@/lib/mcp-agents"

test("a client id that is a URL shows its host; anything else shows as it is", () => {
  expect(agentHost("https://claude.ai/oauth/client.json")).toBe("claude.ai")
  expect(agentHost("http://localhost:3000/client")).toBe("localhost:3000")
  expect(agentHost("client_01HXYZ")).toBe("client_01HXYZ")
  expect(agentHost("javascript:alert(1)")).toBe("javascript:alert(1)")
})

test("an agent is called by the name it gave, else by its client id's host", () => {
  const id = "https://claude.ai/oauth/client.json"
  expect(agentName({ client_id: id, client_name: "Claude" })).toBe("Claude")
  expect(agentName({ client_id: id, client_name: null })).toBe("claude.ai")
  expect(agentName({ client_id: id, client_name: "  " })).toBe("claude.ai")
  expect(agentName({ client_id: id })).toBe("claude.ai")
  expect(agentWithHost({ client_id: "https://evil.example.test/x", client_name: "Claude" })).toBe(
    "Claude (evil.example.test)",
  )
  expect(agentWithHost({ client_id: id })).toBe("claude.ai")
})

test("only http loopback redirects without userinfo are described as this computer", () => {
  for (const ok of [
    "http://localhost:54465",
    "http://localhost",
    "http://127.0.0.1:4567",
    "http://127.2.3.4:9",
    "http://[::1]:54465",
  ])
    expect(isLoopbackRedirect(ok)).toBe(true)
  for (const notLoopback of [
    "https://claude.ai",
    "https://localhost:54465",
    "http://localhost.evil.test:54465",
    "http://127.0.0.1.evil.test:54465",
    "http://user@localhost:54465",
    "http://localhost:54465@evil.test",
    "http://0.0.0.0:54465",
    "com.example.editor:/callback",
    "not a url",
  ])
    expect(isLoopbackRedirect(notLoopback)).toBe(false)
})

test("the MCP address is the server's own base plus /v1/mcp, with no doubled slash", () => {
  expect(mcpEndpoint("https://api.example.test")).toBe("https://api.example.test/v1/mcp")
  expect(mcpEndpoint("https://api.example.test/")).toBe("https://api.example.test/v1/mcp")
})

test("arguments are shown whole, keys and nested values intact", () => {
  const args = { machine: "m1", command: "rm -rf /tmp/x", env: { A: "1" }, long: "x".repeat(500) }
  expect(JSON.parse(argumentsText(args))).toEqual(args)
  expect(argumentsText({})).toBe("{}")
})

test("a pending approval has no result text; every decided state has one", () => {
  expect(approvalStateText("pending")).toBe("")
  for (const state of ["approved", "denied", "expired", "used"] as const) expect(approvalStateText(state)).not.toBe("")
})

test("ticking a toolset adds it once, unticking removes only it, and toolsets this console doesn't list stay", () => {
  expect(withToolset([], "machines", true)).toEqual(["machines"])
  expect(withToolset(["machines"], "machines", true)).toEqual(["machines"])
  expect(withToolset(["machines", "future"], "machines", false)).toEqual(["future"])
})

test("every known toolset is listed, and one the server adds later is listed too", () => {
  expect(toolsetsFor({ write_toolsets: [] }).map((set) => set.id)).toEqual(writeToolsets.map((set) => set.id))
  expect(toolsetsFor({ write_toolsets: ["machines", "future"] }).map((set) => set.id)).toEqual([
    ...writeToolsets.map((set) => set.id),
    "future",
  ])
})

test("an agent's access reads as read only, or as the toolsets it holds beyond reading", () => {
  expect(accessText({ write_toolsets: [] })).toBe("Read only")
  expect(accessText({ write_toolsets: ["machines", "tunnels"] })).toBe("Read, and: Machines, Tunnels")
  expect(accessText({ write_toolsets: ["future"] })).toBe("Read, and: future")
})

test("only a toolset the agent doesn't hold yet asks for a confirmation", () => {
  expect(newlyGranted(["machines"], ["machines", "tunnels"])).toEqual(["tunnels"])
  expect(newlyGranted(["machines", "tunnels"], ["machines"])).toEqual([])
  expect(newlyGranted([], [])).toEqual([])
})

test("approval arguments are rows: text as it is, anything else as JSON, nothing cut", () => {
  const rows = argumentRows({ machine: "m1", force: true, env: { A: "1" }, long: "x".repeat(500) })
  expect(rows.map((row) => row.key)).toEqual(["machine", "force", "env", "long"])
  expect(rows[0].value).toBe("m1")
  expect(rows[1].value).toBe("true")
  expect(JSON.parse(rows[2].value)).toEqual({ A: "1" })
  expect(rows[3].value).toHaveLength(500)
  expect(argumentRows({})).toEqual([])
})

test("a tool reads in plain words; one this console doesn't know reads as its name", () => {
  expect(toolTitle("tunnel_delete")).toBe("Delete a tunnel")
  expect(toolTitle("machine_revoke")).toBe("Remove a machine")
  expect(toolTitle("future_tool")).toBe("Future tool")
})

test("each agent event reads as a phrase with the agent, the tool, the outcome and where it ran", () => {
  const phrase = (action: string, details?: Record<string, unknown>) => mcpPhrase({ action, details })
  expect(phrase("agent.connected", { client_name: "Claude Code", client_id: "https://claude.ai/c.json" })).toBe(
    "Connected Claude Code (claude.ai)",
  )
  expect(phrase("agent.connected", { client_id: "https://claude.ai/c.json" })).toBe("Connected claude.ai")
  expect(phrase("agent.sign_in_expired", { client_name: "Cursor" })).toBe("Cursor signed out: its sign-in expired")
  expect(phrase("agent.disconnected")).toBe("Disconnected an AI agent")
  expect(
    phrase("agent.permissions_changed", { client_name: "Cursor", gained: ["machines", "tunnels"], lost: ["network"] }),
  ).toBe("Allowed Cursor: Machines, Tunnels; No longer allows Cursor: Services and local devices")
  expect(phrase("agent.permissions_changed", { client_name: "Cursor" })).toBe("Changed what Cursor may do")
  expect(phrase("agent_approval.requested", { tool: "tunnel_delete" })).toBe("Approval needed: Delete a tunnel")
  expect(phrase("agent_approval.approved", { tool: "tunnel_delete" })).toBe("Approved Delete a tunnel")
  expect(phrase("agent_approval.denied", { tool: "tunnel_delete" })).toBe("Denied Delete a tunnel")
  expect(phrase("agent_approval.used", { tool: "tunnel_delete" })).toBe("Ran Delete a tunnel with your approval")
  expect(phrase("agent_approval.expired", { tool: "tunnel_delete" })).toBe("Approval for Delete a tunnel expired")
  expect(
    phrase("agent.tool_called", { client_name: "Claude Code", tool: "machine_update", outcome: "ok", source: "local" }),
  ).toBe("Claude Code used Change a machine (succeeded, on your computer)")
  expect(
    phrase("agent.tool_called", { client_name: "Cursor", tool: "machine_list", outcome: "timeout", source: "hosted" }),
  ).toBe("Cursor used List machines (timed out, hosted)")
  expect(
    phrase("agent.tool_called", {
      client_name: "ci-agent",
      tool: "machine_list",
      outcome: "ok",
      source: "hosted",
      api_token: "ci",
    }),
  ).toBe("ci-agent used List machines (succeeded, hosted, API token ci)")
  expect(phrase("agent.tool_called", { tool: "machine_list" })).toBe("an AI agent used List machines")
})

test("other events are not agent events", () => {
  expect(mcpPhrase({ action: "user.signed_in", details: {} })).toBeUndefined()
  expect(mcpPhrase({ action: "mcp.something.new" })).toBeUndefined()
})

test("every setup says how to connect, cites its docs, and ChatGPT has no local install", () => {
  const url = "https://api.example.test/v1/mcp"
  const all = setups(url)
  // The same clients `pb mcp install` knows, read from their table, plus the ones set up only in their own settings.
  const known = [
    ...readFileSync(new URL("../../cli/internal/agentskill/agentskill.go", import.meta.url), "utf8").matchAll(
      /\{ID: "([a-z-]+)", Title: "([^"]+)"/g,
    ),
  ]
  expect(known.length).toBeGreaterThan(20)
  const installed = all.filter((setup) => setup.local?.startsWith("pb mcp install "))
  expect(installed.map((setup) => setup.id).sort()).toEqual(known.map((entry) => entry[1]).sort())
  for (const { id, local } of installed) expect(local).toBe(`pb mcp install ${id}`)
  expect(all.filter((setup) => !installed.includes(setup)).map((setup) => setup.id)).toEqual([
    "chatgpt",
    "jetbrains",
    "trae",
    "other",
  ])
  for (const setup of all) {
    expect(setup.steps.length).toBeGreaterThan(0)
    expect(
      setup.steps.some((step) => step.copy?.code.includes(["jetbrains", "trae"].includes(setup.id) ? '"pb"' : url)),
    ).toBe(true)
    if (setup.id === "other") expect(setup.docs).toBeUndefined()
    else expect(setup.docs?.startsWith("https://")).toBe(true)
  }
  expect(all.find((setup) => setup.id === "other")!.note).toContain("only what the agent needs")
  // The dialog is read while doing: one short line per step, on Unix, Windows, and when unknown.
  for (const variant of [all, setups(url, { windows: false }), setups(url, { windows: true })]) {
    for (const { steps, note = "", localNote = "" } of variant) {
      for (const line of [...steps.map((step) => step.text), note, localNote])
        expect(line.length).toBeLessThanOrEqual(90)
    }
  }
  expect(all.find((setup) => setup.id === "chatgpt")?.local).toBeUndefined()
  expect(all.find((setup) => setup.id === "chatgpt")?.note).toBeUndefined()
  expect(all.find((setup) => setup.id === "chatgpt")?.steps.map((step) => step.text)).toEqual([
    "Open Plugins, press + and choose Add custom MCP server.",
    "Paste the address and choose OAuth.",
    'Tick "I understand and want to continue", then click Create as a plugin.',
    "Install the plugin.",
  ])
  expect(all.find((setup) => setup.id === "claude-desktop")?.steps[0].text).toContain("Customize (or Plugins)")
  expect(all.find((setup) => setup.id === "claude-desktop")?.note).toBe(
    "On Team and Enterprise, an owner adds it first.",
  )
  expect(all.find((setup) => setup.id === "antigravity")?.note).toBeUndefined()
  expect(all.find((setup) => setup.id === "antigravity")?.steps.map((step) => step.text)).toEqual([
    "Add this to ~/.gemini/config/mcp_config.json.",
    "Open Plugins, Installed, MCP Servers and click Authenticate.",
    "Sign in in the browser, then paste the code it gives you.",
  ])
  expect(all.find((setup) => setup.id === "claude-code")?.steps[0].copy?.code).toBe(
    `claude mcp add --transport http paperboat ${url}`,
  )
  expect(JSON.parse(all.find((setup) => setup.id === "cursor")!.steps[0].copy!.code)).toEqual({
    mcpServers: { paperboat: { url } },
  })
  expect(all.find((setup) => setup.id === "codex")?.steps.map((step) => step.copy?.code)).toEqual([
    `codex mcp add paperboat --url ${url}`,
    "codex mcp login paperboat",
  ])
  expect(all.find((setup) => setup.id === "codex")?.steps.map((step) => step.text)).toEqual([
    "Add it. It asks you to sign in.",
    "If sign-in didn’t finish, run this.",
  ])
  expect(all.find((setup) => setup.id === "cursor")?.note).toContain("Formerly Cursor")
  expect(all.find((setup) => setup.id === "devin-desktop")?.steps[0].text).toContain("~/.config/devin/mcp_config.json")
  expect(all.find((setup) => setup.id === "devin-desktop")?.steps[0].text).toContain(
    "%APPDATA%\\devin\\mcp_config.json",
  )
  expect(all.find((setup) => setup.id === "zed")?.steps[0].text).toContain("~/.config/zed/settings.json")
  expect(all.find((setup) => setup.id === "zed")?.steps[0].text).toContain("%APPDATA%\\Zed\\settings.json")
  expect(all.find((setup) => setup.id === "goose")?.steps[0].text).toContain("~/.config/goose/config.yaml")
  expect(all.find((setup) => setup.id === "goose")?.note).toContain("%APPDATA%\\Block\\goose\\config\\config.yaml")
  expect(all.find((setup) => setup.id === "cline")?.steps[0].text).toContain(
    "~/.cline/data/settings/cline_mcp_settings.json",
  )
  const win = setups(url, { windows: true })
  expect(win.find((setup) => setup.id === "devin-desktop")?.steps[0].text).toBe(
    "Add this to %APPDATA%\\devin\\mcp_config.json.",
  )
  expect(win.find((setup) => setup.id === "zed")?.steps[0].text).toBe("Add this to %APPDATA%\\Zed\\settings.json.")
  expect(win.find((setup) => setup.id === "goose")?.steps[0].text).toBe(
    "Add this under extensions in %APPDATA%\\Block\\goose\\config\\config.yaml.",
  )
  expect(win.find((setup) => setup.id === "goose")?.note).toBe("It asks you to sign in.")
  expect(all.find((setup) => setup.id === "junie")?.note).toBe("Then run /mcp authorize paperboat.")
  expect(all.find((setup) => setup.id === "droid")?.note).toBe("Then run droid mcp auth (or /mcp).")
  expect(JSON.parse(all.find((setup) => setup.id === "lm-studio")!.steps[0].copy!.code)).toEqual({
    mcpServers: { paperboat: { url } },
  })
  expect(all.find((setup) => setup.id === "lm-studio")?.note).toBe("It opens the browser to sign in.")
  expect(all.find((setup) => setup.id === "opencode")?.steps.map((step) => step.copy?.code)).toEqual([
    `opencode mcp add paperboat --global --url ${url}`,
    undefined,
  ])
  expect(all.find((setup) => setup.id === "opencode")?.steps[1].text).toContain("/mcps")
  expect(all.find((setup) => setup.id === "opencode")?.note).toBeUndefined()
})

const real = globalThis.fetch
afterEach(() => {
  globalThis.fetch = real
})

function capture(data: unknown) {
  const calls: { url: string; init: RequestInit }[] = []
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    calls.push({ url, init })
    return new Response(JSON.stringify({ data }), { status: 200, headers: { "content-type": "application/json" } })
  }) as unknown as typeof fetch
  return calls
}

const client = {
  id: "c 1",
  client_id: "https://a.test/x",
  connected_at: "2026-12-01T00:00:00Z",
  write_toolsets: ["machines"],
}
const approval = {
  id: "a/1",
  mcp_client_id: "c1",
  client_id: "https://a.test/x",
  tool: "machine_revoke",
  question: "Remove studio from Paperboat for good.",
  arguments: {},
  created_at: "2026-12-01T00:00:00Z",
  expires_at: "2026-12-01T00:10:00Z",
  state: "approved",
}

test("choosing toolsets sends one PATCH with write_toolsets for that client", async () => {
  const calls = capture({ client })
  await setMcpClientToolsets("c 1", ["machines"])
  expect(calls[0].url).toBe("/api/v1/mcp-clients/c%201")
  expect(calls[0].init.method).toBe("PATCH")
  expect(JSON.parse(String(calls[0].init.body))).toEqual({ write_toolsets: ["machines"] })
})

test("disconnecting sends DELETE for that client", async () => {
  const calls = capture({ client })
  await disconnectMcpClient("c 1")
  expect(calls[0].url).toBe("/api/v1/mcp-clients/c%201")
  expect(calls[0].init.method).toBe("DELETE")
})

test("approve and deny each POST to their own path", async () => {
  const calls = capture({ approval })
  await decideMcpApproval("a/1", "approve")
  await decideMcpApproval("a/1", "deny")
  expect(calls.map((call) => [call.init.method, call.url])).toEqual([
    ["POST", "/api/v1/mcp-approvals/a%2F1/approve"],
    ["POST", "/api/v1/mcp-approvals/a%2F1/deny"],
  ])
})
