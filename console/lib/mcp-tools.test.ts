import { describe, expect, test } from "bun:test"
import {
  addTools,
  connectCommand,
  maxTools,
  mcpAccessLabel,
  publishCommand,
  sameTools,
  toolNames,
  toolsLabel,
  toolsProblem,
} from "./mcp-tools"

describe("tools label", () => {
  test("no list means every tool", () => expect(toolsLabel(null)).toBe("All tools"))
  test("a list says how many, singular for one", () => {
    expect(toolsLabel(["search"])).toBe("1 tool")
    expect(toolsLabel(["search", "read"])).toBe("2 tools")
  })
})

describe("who can use it", () => {
  test("only you, or you and the team", () => {
    expect(mcpAccessLabel("private")).toBe("You")
    expect(mcpAccessLabel("team")).toBe("You and team members")
  })
})

describe("adding tools", () => {
  test("splits on spaces, commas and semicolons and keeps each name once", () => {
    expect(toolNames("a, b;c  a\nb")).toEqual(["a", "b", "c"])
  })
  test("appends new names after the existing ones, skipping repeats", () => {
    expect(addTools(["a"], "b, a c")).toEqual({ list: ["a", "b", "c"] })
  })
  test("typing nothing changes nothing", () => expect(addTools(["a"], " , ")).toEqual({ list: ["a"] }))
  test("a name over 128 characters is refused by name, and nothing is added", () => {
    const long = "x".repeat(129)
    expect(addTools(["a"], `b ${long}`)).toEqual({ bad: long })
  })
})

describe("saving", () => {
  test("all tools always saves", () => expect(toolsProblem(null)).toBeNull())
  test("a list needs a tool: empty would refuse every call", () => {
    expect(toolsProblem([])).toBe("Add a tool, or allow all tools.")
    expect(toolsProblem(["a"])).toBeNull()
  })
  test("a list holds at most the server's bound", () => {
    expect(toolsProblem(Array.from({ length: maxTools }, (_, i) => `t${i}`))).toBeNull()
    expect(toolsProblem(Array.from({ length: maxTools + 1 }, (_, i) => `t${i}`))).toContain(String(maxTools))
  })
  test("null and a list are different, order matters", () => {
    expect(sameTools(null, null)).toBe(true)
    expect(sameTools(null, [])).toBe(false)
    expect(sameTools(["a", "b"], ["a", "b"])).toBe(true)
    expect(sameTools(["a", "b"], ["b", "a"])).toBe(false)
  })
})

describe("commands", () => {
  test("connect names the server", () => expect(connectCommand("notes")).toBe("pb mcp connect notes"))
  test("publish has the port, and only the options that are set", () => {
    expect(publishCommand({ name: "notes", port: 8080, path: "/mcp", team: false, tools: [] })).toBe(
      "pb mcp publish notes --port 8080",
    )
    expect(publishCommand({ name: "notes", port: 8080, path: "/v1/mcp", team: true, tools: ["search", "read"] })).toBe(
      "pb mcp publish notes --port 8080 --path /v1/mcp --team --allow-tool search --allow-tool read",
    )
  })
})
