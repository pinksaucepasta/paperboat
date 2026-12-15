import { afterEach, expect, test } from "bun:test"
import {
  agentHost,
  agentName,
  approvalStateText,
  argumentsText,
  decideMcpApproval,
  disconnectMcpClient,
  mcpEndpoint,
  mcpEvent,
  setMcpClientToolsets,
  setups,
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

test("a local tool call reads as agent, tool, outcome and where it ran", () => {
  expect(
    mcpEvent({
      action: "mcp.tool_call",
      details: { client_name: "Claude Code", tool: "machines_list", outcome: "ok", source: "local" },
    }),
  ).toMatchObject({ agent: "Claude Code", tool: "machines_list", outcome: "Succeeded", where: "Local" })
  expect(
    mcpEvent({
      action: "mcp.tool_call.hosted",
      details: { client_id: "https://claude.ai/c.json", tool: "machines_delete", outcome: "denied" },
    }),
  ).toMatchObject({ agent: "claude.ai", outcome: "Denied", where: "Hosted" })
})

test("a grant change names its toolsets; other events are not MCP events", () => {
  expect(mcpEvent({ action: "mcp.authorization.updated", details: { write_toolsets: ["machines", "x"] } })?.toolsets).toEqual([
    "Machines",
    "x",
  ])
  expect(mcpEvent({ action: "auth.login", details: {} })).toBeUndefined()
  expect(mcpEvent({ action: "mcp.authorization.connected" })?.where).toBeUndefined()
})

test("every setup carries the hosted address and cites its docs; ChatGPT has no local install", () => {
  const url = "https://api.example.test/v1/mcp"
  const all = setups(url)
  expect(all.map((setup) => setup.id)).toEqual(["claude-code", "claude-desktop", "chatgpt", "cursor", "vscode", "codex"])
  for (const setup of all) {
    expect(setup.blocks?.some((block) => block.code.includes(url))).toBe(true)
    expect(setup.docs.startsWith("https://")).toBe(true)
  }
  expect(all.find((setup) => setup.id === "chatgpt")?.local).toBeUndefined()
  expect(all.find((setup) => setup.id === "claude-code")?.blocks?.[0].code).toBe(
    `claude mcp add --transport http paperboat ${url}`,
  )
  expect(JSON.parse(all.find((setup) => setup.id === "cursor")!.blocks![0].code)).toEqual({ mcpServers: { paperboat: { url } } })
  expect(JSON.parse(all.find((setup) => setup.id === "vscode")!.blocks![0].code)).toEqual({
    servers: { paperboat: { type: "http", url } },
  })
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

const client = { id: "c 1", client_id: "https://a.test/x", connected_at: "2026-12-01T00:00:00Z", write_toolsets: ["machines"] }
const approval = {
  id: "a/1",
  mcp_client_id: "c1",
  client_id: "https://a.test/x",
  tool: "machines_delete",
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
