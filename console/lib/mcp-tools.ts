/*
 * An MCP server's allowed tools: null lets every tool through, a list lets only those tools/call names through
 * (the publishing machine refuses and audits the rest). The words and rules the list, page and dialog share.
 */

/** The server's bounds on one list (openapi TunnelMCP): names are 1–128 characters, at most 256 of them. */
export const maxTools = 256
const maxToolName = 128

export type Tools = readonly string[] | null

/** "All tools" or "3 tools". */
export const toolsLabel = (tools: Tools) =>
  tools === null ? "All tools" : `${tools.length} ${tools.length === 1 ? "tool" : "tools"}`

/** Who can use a server: only you, or you and the team members who were given access. Never public. */
export const mcpAccessLabel = (mode: "private" | "team") => (mode === "team" ? "You and team members" : "You")

/** The command that connects a local agent, end-to-end encrypted. */
export const connectCommand = (name: string) => `pb mcp connect ${name}`

/** Names typed or pasted, separated by spaces, commas or semicolons; each once, in order. */
export const toolNames = (text: string) => [...new Set(text.split(/[\s,;]+/).filter(Boolean))]

/** Adds typed names to a list: the new list, or the first name that is too long. Any other name is a tool the server may have. */
export function addTools(list: readonly string[], text: string): { list: string[] } | { bad: string } {
  const added = toolNames(text)
  const bad = added.find((name) => name.length > maxToolName)
  if (bad) return { bad }
  return { list: [...list, ...added.filter((name) => !list.includes(name))] }
}

/** Why this choice cannot be saved, or null. An empty list would refuse every call: that is "no tools", not a list. */
export function toolsProblem(tools: Tools): string | null {
  if (tools === null) return null
  if (tools.length === 0) return "Add a tool, or allow all tools."
  if (tools.length > maxTools) return `A list holds at most ${maxTools} tools.`
  return null
}

export const sameTools = (a: Tools, b: Tools) => (a === null || b === null ? a === b : a.join("\n") === b.join("\n"))

/** The command that publishes a server from its machine; the port and the name are as typed, the rest only when set. */
export function publishCommand(input: { name: string; port: number; path: string; team: boolean; tools: readonly string[] }) {
  return [
    `pb mcp publish ${input.name} --port ${input.port}`,
    input.path && input.path !== "/mcp" && `--path ${input.path}`,
    input.team && "--team",
    ...input.tools.map((tool) => `--allow-tool ${tool}`),
  ]
    .filter(Boolean)
    .join(" ")
}
