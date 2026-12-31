import { afterEach, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import {
  accessText,
  agentName,
  appName,
  disconnectMcpClient,
  mcpEndpoint,
  mcpPhrase,
  popularSetups,
  setMcpClientToolsets,
  setups,
  signsInAt,
  webHost,
  writeToolsets,
} from "@/lib/mcp-agents"

test("an app is called by its own name however it writes it; any other keeps the name it gave", () => {
  for (const name of ["claude-code", "Claude Code", "Claude Code (paperboat)", "claude_code"])
    expect(appName(name)).toBe("Claude Code")
  expect(appName("opencode")).toBe("OpenCode")
  expect(appName("codex-mcp-client")).toBe("Codex")
  expect(appName("gemini-cli-mcp-client")).toBe("Gemini CLI")
  expect(appName("Visual Studio Code")).toBe("VS Code")
  expect(appName("claude-ai")).toBe("Claude")
  expect(appName("Claude Helper")).toBe("Claude Helper")
  expect(appName("other")).toBe("other")
})

test("an agent without a name is called by its site, never by an id", () => {
  const id = "https://claude.ai/oauth/client.json"
  expect(agentName({ client_id: id, client_name: "claude-code" })).toBe("Claude Code")
  expect(agentName({ client_id: id, client_name: "  " })).toBe("claude.ai")
  expect(agentName({ client_id: "client_01HXYZ", client_name: null })).toBe("AI agent")
})

test("only a website is named as the place an agent returns to", () => {
  expect(webHost("https://claude.ai/api/callback")).toBe("claude.ai")
  expect(webHost("https://claude.ai@evil.example.test")).toBe("evil.example.test")
  for (const other of ["http://127.0.0.1:52817", "http://localhost:1", "cursor://callback", "not a url"])
    expect(webHost(other)).toBeUndefined()
})

test("the MCP address is the server's own base plus /v1/mcp, with no doubled slash", () => {
  expect(mcpEndpoint("https://api.example.test")).toBe("https://api.example.test/v1/mcp")
  expect(mcpEndpoint("https://api.example.test/")).toBe("https://api.example.test/v1/mcp")
})

test("an agent only reads, or changes the toolsets it holds", () => {
  expect(accessText({ write_toolsets: [] })).toBe("Only reads")
  expect(accessText({ write_toolsets: ["tunnels", "machines"] })).toBe("Machines, Tunnels")
})

test("each agent event says which agent and what happened, without ids", () => {
  const phrase = (action: string, details?: Record<string, unknown>) => mcpPhrase({ action, details })
  expect(phrase("agent.connected", { client_name: "claude-code", client_id: "client_1", toolsets: [] })).toBe(
    "Connected Claude Code",
  )
  expect(phrase("agent.connected", { client_name: "claude-code", toolsets: ["machines", "tunnels"] })).toBe(
    "Connected Claude Code: Machines, Tunnels",
  )
  expect(phrase("agent.sign_in_expired", { client_name: "Codex" })).toBe("Codex was signed out: its sign-in expired")
  expect(phrase("agent.disconnected", { client_id: "client_1" })).toBe("Disconnected an AI agent")
  const changed = (gained: string[], lost: string[]) =>
    phrase("agent.permissions_changed", { client_name: "Codex", gained, lost })
  expect(changed(["machines", "tunnels"], [])).toBe("Allowed Codex: Machines, Tunnels")
  expect(changed([], ["network"])).toBe("Stopped allowing Codex: Services")
  expect(changed(["machines"], ["network"])).toBe("Allowed Codex: Machines; stopped allowing: Services")
  const called = (tool: string, outcome: string) =>
    phrase("agent.tool_called", { client_name: "Codex", tool, outcome, source: "hosted" })
  expect(called("tunnel_delete", "ok")).toBe("Codex deleted a tunnel")
  expect(called("tunnel_delete", "denied")).toBe("Codex tried to delete a tunnel")
  expect(called("machine_list", "error")).toBe("Codex could not list machines")
  expect(called("machine_list", "timeout")).toBe("Codex could not list machines in time")
  expect(called("future_tool", "ok")).toBe("Codex used future tool")
})

/** The tools of the hosted server, from the catalog it serves. */
const catalog = ["links", "machines", "network", "workspace"]
  .map((file) => readFileSync(new URL(`../../shared/mcpcatalog/${file}.go`, import.meta.url), "utf8"))
  .join("\n")

test("the permissions are the toolsets of the tools that need one", () => {
  const needed = [...catalog.matchAll(/Toolset: "([a-z]+)".*Scope: /g)].map((match) => match[1])
  expect([...new Set(needed)].sort()).toEqual(writeToolsets.map((set): string => set.id).sort())
})

test("every tool of the catalog reads in words", () => {
  const tools = [...catalog.matchAll(/Tool\{Name: "([a-z_]+)"/g)].map((match) => match[1])
  expect(tools.length).toBeGreaterThan(20)
  for (const tool of tools)
    expect(mcpPhrase({ action: "agent.tool_called", details: { tool } })).not.toBe(
      `an AI agent used ${tool.replaceAll("_", " ")}`,
    )
})

test("other events are not agent events", () => {
  expect(mcpPhrase({ action: "user.signed_in", details: {} })).toBeUndefined()
  expect(mcpPhrase({ action: "agent.something_new" })).toBeUndefined()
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
  expect(all.find((setup) => setup.id === "devin-desktop")?.steps[0].text).toContain("~/.config/devin/mcp_config.json")
  expect(all.find((setup) => setup.id === "devin-desktop")?.steps[0].text).toContain(
    "%APPDATA%\\devin\\mcp_config.json",
  )
  expect(all.find((setup) => setup.id === "zed")?.steps[0].text).toContain("~/.config/zed/settings.json")
  expect(all.find((setup) => setup.id === "zed")?.steps[0].text).toContain("%APPDATA%\\Zed\\settings.json")
  expect(all.find((setup) => setup.id === "goose")?.steps[0].text).toContain("~/.config/goose/config.yaml")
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
  expect(all.find((setup) => setup.id === "junie")?.note).toBe("Then run /mcp authorize paperboat.")
  expect(all.find((setup) => setup.id === "droid")?.note).toBe("Then run droid mcp auth (or /mcp).")
  expect(JSON.parse(all.find((setup) => setup.id === "lm-studio")!.steps[0].copy!.code)).toEqual({
    mcpServers: { paperboat: { url } },
  })
  // A note only where someone could not finish without it.
  expect(all.filter((setup) => setup.note).map((setup) => setup.id)).toEqual([
    "claude-desktop",
    "junie",
    "droid",
    "kimi-code",
    "visual-studio",
    "jetbrains",
    "trae",
    "other",
  ])
  // Waiting for the agent makes sense only where it signs in: not with an API token, and not with pb.
  const silent = all.filter((setup) => !signsInAt(setup, url)).map((setup) => setup.id)
  expect(silent).toEqual(["auggie", "jetbrains", "trae"])
  for (const id of popularSetups) expect(all.some((setup) => setup.id === id)).toBe(true)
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
  needs_approval: false,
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
